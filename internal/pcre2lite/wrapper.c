/*
 * wrapper.c - implementation of the stable C ABI declared in wrapper.h.
 *
 * Built against the trimmed PCRE2 8-bit interpreter. PCRE2_CODE_UNIT_WIDTH is
 * defined to 8 by the cgo CFLAGS, so the unsuffixed pcre2_* macros resolve to
 * the _8 variants. JIT is never referenced.
 */

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef P2L_CHECK_SCRATCH
#include "pcre2_internal.h"
#else
#include "pcre2.h"
#endif
#include "wrapper.h"
#include "capture_bridge.h"

#define P2L_STRINGIFY2(x) #x
#define P2L_STRINGIFY(x) P2L_STRINGIFY2(x)

/* Branch-length cap for variable-length lookbehind assertions. PCRE2 10.47
   defaults to 255; we raise it so realistic bounded lookbehinds compile. */
#define P2L_MAX_VARLOOKBEHIND 65535u

struct p2l_regex {
    pcre2_code          *code;
    pcre2_match_context *mcontext;   /* read-only during matching; may be NULL */
    uint32_t             capture_count;   /* capturing subpatterns, excluding 0 */
    uint32_t             name_count;
    uint32_t             name_entry_size;
    PCRE2_SPTR           name_table;      /* points into code, valid until free */
    int                  utf;             /* nonzero when compiled with PCRE2_UTF */
    uint32_t             match_limit;
    uint32_t             depth_limit;
};

struct p2l_scratch {
    pcre2_match_data *md;
    uint8_t small[P2L_SHORT_BYTES];
};

typedef struct {
    size_t capture_capacity;
    uintptr_t handle;
    size_t *staged;
} p2l_bridge_data;

static void clear_error(p2l_error *error) {
    if (error != NULL) {
        error->code = 0;
        error->offset = 0;
        error->message[0] = '\0';
    }
}

static void fill_error(p2l_error *error, int code, size_t offset) {
    if (error == NULL) {
        return;
    }
    error->code = code;
    error->offset = offset;
    PCRE2_UCHAR buf[256];
    int n = pcre2_get_error_message(code, buf, sizeof(buf) / sizeof(buf[0]));
    if (n > 0) {
        size_t len = (size_t)n;
        if (len >= sizeof(error->message)) {
            len = sizeof(error->message) - 1;
        }
        memcpy(error->message, buf, len);
        error->message[len] = '\0';
    } else {
        error->message[0] = '\0';
    }
}

static uint32_t translate_compile_options(uint32_t options) {
    uint32_t out = 0;
    if (options & P2L_OPT_UTF)               out |= PCRE2_UTF;
    if (options & P2L_OPT_UCP)               out |= PCRE2_UCP;
    if (options & P2L_OPT_CASELESS)          out |= PCRE2_CASELESS;
    if (options & P2L_OPT_MULTILINE)         out |= PCRE2_MULTILINE;
    if (options & P2L_OPT_DOTALL)            out |= PCRE2_DOTALL;
    if (options & P2L_OPT_EXTENDED)          out |= PCRE2_EXTENDED;
    if (options & P2L_OPT_UNGREEDY)          out |= PCRE2_UNGREEDY;
    if (options & P2L_OPT_ANCHORED)          out |= PCRE2_ANCHORED;
    if (options & P2L_OPT_DOLLAR_ENDONLY)    out |= PCRE2_DOLLAR_ENDONLY;
    if (options & P2L_OPT_FIRSTLINE)         out |= PCRE2_FIRSTLINE;
    if (options & P2L_OPT_NO_AUTO_CAPTURE)   out |= PCRE2_NO_AUTO_CAPTURE;
    if (options & P2L_OPT_ENDANCHORED)       out |= PCRE2_ENDANCHORED;
    if (options & P2L_OPT_ALLOW_EMPTY_CLASS) out |= PCRE2_ALLOW_EMPTY_CLASS;
    if (options & P2L_OPT_DUPNAMES)          out |= PCRE2_DUPNAMES;
    if (options & P2L_OPT_NEVER_UCP)         out |= PCRE2_NEVER_UCP;
    if (options & P2L_OPT_MATCH_UNSET_BACKREF) out |= PCRE2_MATCH_UNSET_BACKREF;
    return out;
}

static uint32_t translate_match_options(uint32_t options, int utf) {
    uint32_t out = 0;
    if (options & P2L_MOPT_ANCHORED)         out |= PCRE2_ANCHORED;
    if (options & P2L_MOPT_NOTBOL)           out |= PCRE2_NOTBOL;
    if (options & P2L_MOPT_NOTEOL)           out |= PCRE2_NOTEOL;
    if (options & P2L_MOPT_NOTEMPTY)         out |= PCRE2_NOTEMPTY;
    if (options & P2L_MOPT_NOTEMPTY_ATSTART) out |= PCRE2_NOTEMPTY_ATSTART;
    if (options & P2L_MOPT_ENDANCHORED)      out |= PCRE2_ENDANCHORED;
    if ((options & P2L_MOPT_NO_UTF_CHECK) && utf) out |= PCRE2_NO_UTF_CHECK;
    return out;
}

/* Inverse of translate_match_options: convert native PCRE2 match options back
   into the wrapper's P2L_MOPT_* bitmask. Used to encode the cross-batch resume
   token returned by p2l_match_all so the next call can reconstruct the exact
   PCRE2 options (e.g. the PCRE2_NOTEMPTY_ATSTART produced by pcre2_next_match).
   The caller separately tracks the validation state of this scan. */
static uint32_t untranslate_match_options(uint32_t options) {
    uint32_t out = 0;
    if (options & PCRE2_ANCHORED)         out |= P2L_MOPT_ANCHORED;
    if (options & PCRE2_NOTBOL)           out |= P2L_MOPT_NOTBOL;
    if (options & PCRE2_NOTEOL)           out |= P2L_MOPT_NOTEOL;
    if (options & PCRE2_NOTEMPTY)         out |= P2L_MOPT_NOTEMPTY;
    if (options & PCRE2_NOTEMPTY_ATSTART) out |= P2L_MOPT_NOTEMPTY_ATSTART;
    if (options & PCRE2_ENDANCHORED)      out |= P2L_MOPT_ENDANCHORED;
    return out;
}

static int map_match_error(int rc, p2l_error *error) {
    fill_error(error, rc, 0);
    if (rc == PCRE2_ERROR_PARTIAL)            return P2L_ERR_PARTIAL;
    if (rc == PCRE2_ERROR_MATCHLIMIT)         return P2L_ERR_MATCHLIMIT;
    if (rc == PCRE2_ERROR_DEPTHLIMIT)         return P2L_ERR_DEPTHLIMIT;
    if (rc == PCRE2_ERROR_NOMEMORY)           return P2L_ERR_NOMEMORY;
    if (rc == PCRE2_ERROR_BADUTFOFFSET)       return P2L_ERR_BADUTF;
    /* The UTF validity errors occupy a contiguous range. */
    if (rc <= PCRE2_ERROR_UTF8_ERR1 && rc >= PCRE2_ERROR_UTF32_ERR2) {
        return P2L_ERR_BADUTF;
    }
    return P2L_ERR_INTERNAL;
}

p2l_regex *p2l_compile(const uint8_t *pattern, size_t pattern_len,
                       uint32_t options, uint32_t match_limit,
                       uint32_t depth_limit, p2l_error *error) {
    clear_error(error);

    if (pattern == NULL && pattern_len > 0) {
        if (error != NULL) {
            error->code = P2L_ERR_NULLARG;
            snprintf(error->message, sizeof(error->message), "pattern is NULL");
        }
        return NULL;
    }

    static const uint8_t empty = 0;
    const uint8_t *pat = (pattern == NULL) ? &empty : pattern;

    /* Raise the variable-length lookbehind branch-length cap (default 255 in
       PCRE2 10.47) so that realistic bounded variable-length lookbehinds -- e.g.
       (?<="text":\s{0,512}") -- compile. This widens compatibility with .NET /
       dlclark, which impose no such limit. The context is only needed during
       compilation and is freed immediately afterwards. */
    pcre2_compile_context *ccontext = pcre2_compile_context_create(NULL);
    if (ccontext != NULL) {
        pcre2_set_max_varlookbehind(ccontext, P2L_MAX_VARLOOKBEHIND);
    }

    int errcode = 0;
    PCRE2_SIZE erroffset = 0;
    pcre2_code *code = pcre2_compile((PCRE2_SPTR)pat, pattern_len,
                                     translate_compile_options(options),
                                     &errcode, &erroffset, ccontext);
    if (ccontext != NULL) {
        pcre2_compile_context_free(ccontext);
    }
    if (code == NULL) {
        fill_error(error, errcode, erroffset);
        return NULL;
    }

    p2l_regex *r = (p2l_regex *)calloc(1, sizeof(*r));
    if (r == NULL) {
        pcre2_code_free(code);
        if (error != NULL) {
            error->code = P2L_ERR_NOMEMORY;
            snprintf(error->message, sizeof(error->message), "out of memory");
        }
        return NULL;
    }
    r->code = code;

    uint32_t cc = 0;
    pcre2_pattern_info(code, PCRE2_INFO_CAPTURECOUNT, &cc);
    r->capture_count = cc;
    pcre2_pattern_info(code, PCRE2_INFO_NAMECOUNT, &r->name_count);
    pcre2_pattern_info(code, PCRE2_INFO_NAMEENTRYSIZE, &r->name_entry_size);
    pcre2_pattern_info(code, PCRE2_INFO_NAMETABLE, &r->name_table);
    uint32_t actual = 0;
    pcre2_pattern_info(code, PCRE2_INFO_ALLOPTIONS, &actual);
    r->utf = (actual & PCRE2_UTF) != 0;
    r->match_limit = match_limit;
    r->depth_limit = depth_limit;

    if (match_limit > 0 || depth_limit > 0) {
        r->mcontext = pcre2_match_context_create(NULL);
        if (r->mcontext == NULL) {
            pcre2_code_free(code);
            free(r);
            if (error != NULL) {
                error->code = P2L_ERR_NOMEMORY;
                snprintf(error->message, sizeof(error->message),
                         "out of memory (match context)");
            }
            return NULL;
        }
        if (match_limit > 0) {
            pcre2_set_match_limit(r->mcontext, match_limit);
        }
        if (depth_limit > 0) {
            pcre2_set_depth_limit(r->mcontext, depth_limit);
        }
    }

    return r;
}

void p2l_free(p2l_regex *regex) {
    if (regex == NULL) {
        return;
    }
    if (regex->mcontext != NULL) {
        pcre2_match_context_free(regex->mcontext);
    }
    if (regex->code != NULL) {
        pcre2_code_free(regex->code);
    }
    free(regex);
}

p2l_scratch *p2l_scratch_new(const p2l_regex *regex) {
    if (regex == NULL || regex->code == NULL) {
        return NULL;
    }
    return (p2l_scratch *)calloc(1, sizeof(p2l_scratch));
}

void p2l_scratch_free(p2l_scratch *scratch) {
    if (scratch != NULL) {
        pcre2_match_data_free(scratch->md);
        free(scratch);
    }
}

size_t p2l_scratch_frames(const p2l_scratch *scratch) {
    return scratch->md ? pcre2_get_match_data_heapframes_size(scratch->md) : 0;
}

/* PCRE2 retains the subject in both match data and interpreter frames. Cache
   only data that has seen C-owned bytes. Borrow long inputs directly, with
   match data whose lifetime ends before the cgo call returns. Callouts also
   borrow the original input to preserve their view of the subject. */
static pcre2_match_data *begin_match(const p2l_regex *regex, p2l_scratch *s,
                                     const uint8_t **subject, size_t len) {
    if (s == NULL || len > sizeof(s->small))
        return pcre2_match_data_create_from_pattern(regex->code, NULL);
    if (s->md == NULL) {
        s->md = pcre2_match_data_create_from_pattern(regex->code, NULL);
        if (s->md == NULL) return NULL;
#ifdef P2L_CHECK_SCRATCH
        /* Early match errors may leave the subject field untouched. */
        s->md->subject = NULL;
#endif
    }
    if (len != 0) memcpy(s->small, *subject, len);
    *subject = s->small;
    return s->md;
}

static void end_match(p2l_scratch *s, pcre2_match_data *md, size_t len) {
    if (s != NULL && s->md == md) {
#ifdef P2L_CHECK_SCRATCH
        if (md->subject != NULL && md->subject != s->small) abort();
#endif
        memset(s->small, 0, len);
        if (p2l_scratch_frames(s) <= 64 * 1024) return;
        s->md = NULL;
    }
    pcre2_match_data_free(md);
}

int p2l_bridge_callout(pcre2_callout_block *block, void *data) {
    p2l_callout_block stable;
    stable.number = block->callout_number;
    stable.capture_top = block->capture_top;
    stable.current_position = (size_t)block->current_position;
    stable.subject = (const uint8_t *)block->subject;
    stable.subject_length = (size_t)block->subject_length;
    p2l_bridge_data *bridge = (p2l_bridge_data *)data;
    /* Only groups whose placeholders have already participated are live.
       Stage the callback's changes in private storage. A failed assertion
       or an error discards them before backtracking. */
    size_t top = block->capture_top;
    if (top > bridge->capture_capacity) return PCRE2_ERROR_INTERNAL;
    memcpy(bridge->staged, block->offset_vector, 2 * top * sizeof(size_t));
    stable.capture_capacity = top;
    stable.offsets = bridge->staged;
    return p2l_go_callout(bridge->handle, &stable);
}

void p2l_commit_captures(void *data, PCRE2_SIZE *frame, size_t count) {
    const p2l_bridge_data *bridge = (const p2l_bridge_data *)data;
    /* PCRE2's private frame starts at group 1. Foffset_top counts slots,
       not pairs. The staged array includes the public group 0. */
    if (count != 0 && count <= 2 * (bridge->capture_capacity - 1))
        memcpy(frame, bridge->staged + 2, count * sizeof(*frame));
}

static int p2l_match_impl(const p2l_regex *regex, const uint8_t *subject,
                          size_t subject_len, size_t start_offset,
                          uint32_t options, p2l_scratch *scratch,
                          uintptr_t callout_handle, p2l_span *spans,
                          size_t span_capacity, size_t *span_count,
                          p2l_error *error) {
    clear_error(error);
    if (span_count != NULL) {
        *span_count = 0;
    }

    if (regex == NULL || regex->code == NULL) {
        return P2L_ERR_NULLARG;
    }
    if (subject == NULL && subject_len > 0) {
        return P2L_ERR_NULLARG;
    }

    static const uint8_t empty = 0;
    const uint8_t *subj = (subject == NULL) ? &empty : subject;

    if (callout_handle != 0) scratch = NULL;
    pcre2_match_data *md = begin_match(regex, scratch, &subj, subject_len);
    if (md == NULL) return P2L_ERR_NOMEMORY;

    pcre2_match_context *callout_context = NULL;
    pcre2_match_context *mcontext = regex->mcontext;
    p2l_bridge_data bridge;
    if (callout_handle != 0) {
        callout_context = pcre2_match_context_create(NULL);
        if (callout_context == NULL) {
            end_match(scratch, md, subject_len);
            return P2L_ERR_NOMEMORY;
        }
        if (regex->match_limit > 0) {
            pcre2_set_match_limit(callout_context, regex->match_limit);
        }
        if (regex->depth_limit > 0) {
            pcre2_set_depth_limit(callout_context, regex->depth_limit);
        }
        bridge.capture_capacity = (size_t)regex->capture_count + 1;
        bridge.handle = callout_handle;
        bridge.staged = malloc(2 * bridge.capture_capacity * sizeof(size_t));
        if (bridge.staged == NULL) {
            pcre2_match_context_free(callout_context);
            end_match(scratch, md, subject_len);
            return P2L_ERR_NOMEMORY;
        }
        pcre2_set_callout(callout_context, p2l_bridge_callout, &bridge);
        mcontext = callout_context;
    }

    int rc = pcre2_match(regex->code, (PCRE2_SPTR)subj, subject_len,
                         start_offset, translate_match_options(options, regex->utf),
                         md, mcontext);

    int result;
    if (rc >= 0) {
        size_t groups = (size_t)regex->capture_count + 1;
        if (span_count != NULL) {
            *span_count = groups;
        }
        if (spans != NULL) {
            if (span_capacity < groups) {
                result = P2L_ERR_SHORTBUF;
                goto done;
            }
            PCRE2_SIZE *ov = pcre2_get_ovector_pointer(md);
            for (size_t i = 0; i < groups; i++) {
                spans[i].start = (size_t)ov[2 * i];
                spans[i].end = (size_t)ov[2 * i + 1];
            }
        }
        result = (rc > 0) ? rc : (int)groups;
    } else if (rc == PCRE2_ERROR_NOMATCH) {
        result = 0;
    } else {
        result = map_match_error(rc, error);
    }

done:
    if (callout_context != NULL) {
        free(bridge.staged);
        pcre2_match_context_free(callout_context);
    }
    end_match(scratch, md, subject_len);
    return result;
}

int p2l_match(const p2l_regex *regex, const uint8_t *subject, size_t subject_len,
              size_t start_offset, uint32_t options, p2l_scratch *scratch,
              p2l_span *spans, size_t span_capacity, size_t *span_count,
              p2l_error *error) {
    return p2l_match_impl(regex, subject, subject_len, start_offset, options,
                          scratch, 0, spans, span_capacity, span_count, error);
}

int p2l_match_callout(const p2l_regex *regex, const uint8_t *subject,
                      size_t subject_len, size_t start_offset, uint32_t options,
                      p2l_scratch *scratch, uintptr_t handle,
                      p2l_span *spans, size_t span_capacity,
                      size_t *span_count, p2l_error *error) {
    return p2l_match_impl(regex, subject, subject_len, start_offset, options,
                          scratch, handle, spans, span_capacity, span_count,
                          error);
}

int p2l_match_all(const p2l_regex *regex, const uint8_t *subject,
                  size_t subject_len, size_t start_offset, uint32_t in_options,
                  p2l_scratch *scratch, p2l_span *spans, size_t span_capacity,
                  size_t max_matches, int index_only, size_t *out_match_count,
                  size_t *out_next_start, uint32_t *out_next_options,
                  p2l_error *error) {
    clear_error(error);
    if (out_match_count != NULL) {
        *out_match_count = 0;
    }
    if (out_next_start != NULL) {
        *out_next_start = subject_len;
    }
    if (out_next_options != NULL) {
        *out_next_options = 0;
    }

    if (regex == NULL || regex->code == NULL) {
        return P2L_ERR_NULLARG;
    }
    if (subject == NULL && subject_len > 0) {
        return P2L_ERR_NULLARG;
    }
    if (spans == NULL || max_matches == 0) {
        return P2L_ERR_NULLARG;
    }

    static const uint8_t empty = 0;
    const uint8_t *subj = (subject == NULL) ? &empty : subject;

    pcre2_match_data *md = begin_match(regex, scratch, &subj, subject_len);
    if (md == NULL) return P2L_ERR_NOMEMORY;

    const size_t stride = index_only ? 1 : (size_t)regex->capture_count + 1;
    size_t count = 0;
    PCRE2_SIZE pos = start_offset;
    const int utf = regex->utf;
    int validated = (in_options & P2L_MOPT_NO_UTF_CHECK) != 0;
    /* mopts is kept in native PCRE2 option space. The first attempt uses the
       caller's translated options; later attempts use the resume options that
       pcre2_next_match() computes (0 or PCRE2_NOTEMPTY_ATSTART). */
    uint32_t mopts = translate_match_options(in_options & ~(uint32_t)P2L_MOPT_NO_UTF_CHECK, utf);
    int rc_more = 0; /* 0 = exhausted, 1 = buffer full (resume) */

    for (;;) {
        if (count >= max_matches || (count + 1) * stride > span_capacity) {
            /* Buffer full: hand back the resume cursor and options. */
            if (out_next_start != NULL) {
                *out_next_start = pos;
            }
            if (out_next_options != NULL) {
                *out_next_options = untranslate_match_options(mopts);
                if (utf && validated) *out_next_options |= P2L_MOPT_NO_UTF_CHECK;
            }
            rc_more = 1;
            break;
        }

        uint32_t call_opts = mopts;
        if (utf && validated) {
            /* A UTF pattern containing \C can end inside a code point. */
            if (pos < subject_len && (subj[pos] & 0xc0) == 0x80) {
                rc_more = map_match_error(PCRE2_ERROR_BADUTFOFFSET, error);
                break;
            }
            call_opts |= PCRE2_NO_UTF_CHECK;
        }
        int rc = pcre2_match(regex->code, (PCRE2_SPTR)subj, subject_len, pos,
                             call_opts, md, regex->mcontext);
        validated = 1; /* subject proven valid (or rejected) by the first call */

        if (rc == PCRE2_ERROR_NOMATCH) {
            /* pcre2_next_match() resumes empty matches with PCRE2_NOTEMPTY_ATSTART
               but WITHOUT anchoring, so every pcre2_match call is a forward
               search. A NOMATCH is therefore always genuine -- no further
               matches exist -- and no manual bump-along is required. */
            break;
        }
        if (rc < 0) {
            rc_more = map_match_error(rc, error);
            break;
        }

        PCRE2_SIZE *ov = pcre2_get_ovector_pointer(md);
        p2l_span *dst = spans + count * stride;
        for (size_t i = 0; i < stride; i++) {
            dst[i].start = (size_t)ov[2 * i];
            dst[i].end = (size_t)ov[2 * i + 1];
        }
        count++;

        if (index_only == 1 && ov[0] == ov[1]) {
            if (ov[1] == subject_len) break;
            pos = ov[1] + 1;
            while (utf && pos < subject_len && (subj[pos] & 0xc0) == 0x80) pos++;
            mopts = 0;
            continue;
        }

        /* Advance to the next match using the official PCRE2 10.47 iteration
           helper. It encapsulates empty-match advancement and the rare
           \K-in-lookaround case, returning FALSE when iteration is complete. */
        if (!pcre2_next_match(md, &pos, &mopts)) {
            break;
        }
    }

    if (out_match_count != NULL) {
        *out_match_count = count;
    }
    end_match(scratch, md, subject_len);
    return rc_more;
}

p2l_compiled p2l_compile_info(const uint8_t *pattern, size_t length,
                              uint32_t options, uint32_t match_limit,
                              uint32_t depth_limit, p2l_error *error) {
    p2l_regex *r = p2l_compile(pattern, length, options, match_limit, depth_limit, error);
    p2l_compiled info = {0};
    if (r != NULL) {
        info.regex = r;
        info.groups = p2l_capture_count(r);
        info.names = p2l_name_count(r);
        info.name_entry_size = r->name_entry_size;
        info.name_table = r->name_table;
        info.utf = r->utf;
    }
    return info;
}

/* A record never sees its neighbours, even for lookbehind, anchors and NUL.
   This match data is reused only within this call, never pooled: subject
   and interpreter frame pointers may refer directly into the caller's slab. */
int p2l_match_ranges(const p2l_regex *r, const uint8_t *data, size_t len,
                     const size_t *ends, size_t count, size_t start,
                     p2l_range_results *out, p2l_error *error) {
    static const uint8_t empty = 0;
    out->completed = 0;
    if (count > sizeof(out->hits)) return P2L_ERR_SHORTBUF;
    if (data == NULL) data = &empty;
    pcre2_match_data *md = pcre2_match_data_create_from_pattern(r->code, NULL);
    if (md == NULL) return P2L_ERR_NOMEMORY;
    int status = 0;
    for (size_t i = 0; i < count; i++) {
        size_t end = ends[i];
        if (end < start || end > len) {
            status = P2L_ERR_OFFSET;
            break;
        }
        int rc = pcre2_match(r->code, data + start, end - start, 0, 0, md, r->mcontext);
        if (rc < 0 && rc != PCRE2_ERROR_NOMATCH) {
            status = map_match_error(rc, error);
            break;
        }
        out->hits[i] = rc >= 0;
        out->completed++;
        start = end;
    }
    pcre2_match_data_free(md);
    return status;
}

int p2l_match_records(const p2l_regex *regex, p2l_scratch *scratch,
                       p2l_records *records, size_t count, p2l_error *error) {
    size_t pos = 0;
    records->completed = 0;
    if (count > sizeof(records->results)) return P2L_ERR_SHORTBUF;
    for (size_t i = 0; i < count; i++) {
        size_t n = records->lengths[i];
        if (n > sizeof(records->data) - pos) return P2L_ERR_SHORTBUF;
        int rc = p2l_match(regex, records->data + pos, n, 0, 0, scratch,
                           NULL, 0, NULL, error);
        if (rc < 0) return rc;
        records->results[i] = rc > 0;
        records->completed++;
        pos += n;
    }
    return 0;
}

size_t p2l_capture_count(const p2l_regex *regex) {
    if (regex == NULL) {
        return 0;
    }
    return (size_t)regex->capture_count + 1; /* include group 0 */
}

size_t p2l_name_count(const p2l_regex *regex) {
    if (regex == NULL) {
        return 0;
    }
    return (size_t)regex->name_count;
}

int p2l_group_name(const p2l_regex *regex, size_t index,
                   char *name_buf, size_t name_buf_len, uint32_t *out_number) {
    if (regex == NULL) {
        return P2L_ERR_NULLARG;
    }
    if (index >= regex->name_count) {
        return P2L_ERR_BADOPTION;
    }
    PCRE2_SPTR entry = regex->name_table + index * regex->name_entry_size;
    /* For the 8-bit library the group number occupies the first two code units
       (bytes), most significant first, followed by the NUL-terminated name. */
    uint32_t num = ((uint32_t)entry[0] << 8) | (uint32_t)entry[1];
    const char *name = (const char *)(entry + 2);
    size_t len = strlen(name);
    if (out_number != NULL) {
        *out_number = num;
    }
    if (name_buf != NULL && name_buf_len > 0) {
        size_t n = (len < name_buf_len - 1) ? len : name_buf_len - 1;
        memcpy(name_buf, name, n);
        name_buf[n] = '\0';
    }
    return (int)len;
}

const char *p2l_version(void) {
    return "PCRE2-Lite (PCRE2 "
           P2L_STRINGIFY(PCRE2_MAJOR) "." P2L_STRINGIFY(PCRE2_MINOR)
           ", 8-bit, JIT disabled)";
}
