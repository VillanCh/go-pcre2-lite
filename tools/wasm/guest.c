/* Reactor compiled only by build.sh. Each instance has exactly one owner.
   All offsets and pointers in the ABI are 32-bit little-endian words.
   Reuse the native wrapper, including error translation and global cursor. */
#include "wrapper.h"
__attribute__((import_module("env"), import_name("callout")))
int p2l_go_callout(uintptr_t handle, p2l_callout_block *block);
#include "wrapper.c"

typedef struct {
    p2l_regex *re;
    p2l_scratch *scratch;
} program;

typedef struct {
    p2l_error error;
    size_t groups, names, width;
    const uint8_t *table;
    int utf;
    size_t count, next;
    uint32_t options;
    p2l_range_results ranges;
} response;

/* Reject layout changes at generation time. These word offsets are read
   from little-endian guest memory by portable.go on all host architectures. */
_Static_assert(offsetof(response, groups) == 264, "compile result ABI");
_Static_assert(offsetof(response, count) == 284, "scan result ABI");
_Static_assert(offsetof(response, ranges) == 296, "record result ABI");
_Static_assert(offsetof(p2l_callout_block, offsets) == 24, "callout ABI");
_Static_assert(sizeof(p2l_span) == 8, "span ABI");
static response result;
static uint8_t *buffer;
static size_t capacity;

#define EXPORT(name) __attribute__((export_name(#name)))
EXPORT(response_ptr) response *response_ptr(void) { return &result; }

EXPORT(reserve) uint8_t *reserve(size_t size) {
    if (capacity < size) {
        uint8_t *p = realloc(buffer, size);
        if (p == NULL) return NULL;
        buffer = p;
        capacity = size;
    }
    return buffer;
}

EXPORT(compile) program *compile(size_t len, uint32_t flags, uint32_t match, uint32_t depth) {
    p2l_compiled info = p2l_compile_info(buffer, len, flags, match, depth, &result.error);
    if (!info.regex) return NULL;
    program *p = malloc(sizeof(*p));
    if (!p || !(p->scratch = p2l_scratch_new(info.regex))) {
        free(p);
        p2l_free(info.regex);
        fill_error(&result.error, PCRE2_ERROR_NOMEMORY, 0);
        return NULL;
    }
    p->re = info.regex;
    result.groups = info.groups;
    result.names = info.names;
    result.width = info.name_entry_size;
    result.table = info.name_table;
    result.utf = info.utf;
    return p;
}

EXPORT(dispose) void dispose(program *p) {
    p2l_scratch_free(p->scratch);
    p2l_free(p->re);
    free(p);
}

EXPORT(match) int match(program *p, size_t len, size_t start, uint32_t flags,
                         size_t span_offset, size_t n, int callback) {
    p2l_span *spans = n ? (p2l_span *)(buffer + span_offset) : NULL;
    return p2l_match_callout(p->re, buffer, len, start, flags, p->scratch, callback,
                             spans, n, NULL, &result.error);
}

EXPORT(scan) int scan(program *p, size_t len, size_t start, uint32_t flags,
                       size_t span_offset, size_t n, size_t max, int indices) {
    return p2l_match_all(p->re, buffer, len, start, flags, p->scratch,
                         (p2l_span *)(buffer + span_offset), n, max, indices,
                         &result.count, &result.next, &result.options, &result.error);
}

EXPORT(records) int records(program *p, size_t len, size_t offset, size_t count) {
    return p2l_match_ranges(p->re, buffer, len, (size_t *)(buffer + offset),
                            count, 0, &result.ranges, &result.error);
}
