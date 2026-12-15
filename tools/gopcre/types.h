/* Freestanding declarations for translating the 8-bit interpreter.
   No host C headers, locale, libc or platform-specific macros. */
#ifndef P2GO_TYPES
#define P2GO_TYPES
typedef unsigned char uint8_t;
typedef signed char int8_t;
typedef unsigned short uint16_t;
typedef short int16_t;
typedef unsigned int uint32_t;
typedef int int32_t;
typedef unsigned long long uint64_t;
typedef long long int64_t;
typedef unsigned long size_t;
typedef long ptrdiff_t;
typedef unsigned long uintptr_t;
typedef long intptr_t;
#define NULL ((void*)0)
#define offsetof(t,x) ((size_t)(&((t*)0)->x))
#define INT_MAX 2147483647
#define INT64_MAX 9223372036854775807LL
#define UINT16_MAX 65535
#define UINT32_MAX 4294967295U
#define SIZE_MAX ((size_t)-1)
#define CHAR_BIT 8
void *malloc(size_t);
void *calloc(size_t,size_t);
void free(void*);
void *memcpy(void*,const void*,size_t);
void *memmove(void*,const void*,size_t);
void *memset(void*,int,size_t);
int memcmp(const void*,const void*,size_t);
void *memchr(const void*,int,size_t);
char *strchr(const char*,int);
size_t strlen(const char*);
int snprintf(char*,size_t,const char*);
#endif
