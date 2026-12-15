/* Included only by the interpreter and the private compatibility bridge. */
#ifndef P2L_CAPTURE_BRIDGE_H
#define P2L_CAPTURE_BRIDGE_H

#if PCRE2_MAJOR != 10 || PCRE2_MINOR != 47 || PCRE2_CODE_UNIT_WIDTH != 8
#error "Review the private callout frame hook before updating PCRE2"
#endif

int p2l_bridge_callout(pcre2_callout_block *, void *);
void p2l_commit_captures(void *, PCRE2_SIZE *, size_t);

#endif
