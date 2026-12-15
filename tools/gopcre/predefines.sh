#!/bin/sh
case " $* " in
*" -dM "*) cat <<'PRE'
#define __STDC__ 1
#define __UINT16_TYPE__ short unsigned int
#define __INT32_TYPE__ int
#define __INT64_TYPE__ long int
#define __UINT32_TYPE__ unsigned int
#define __UINT64_TYPE__ unsigned long int
#define __INTPTR_TYPE__ long int
#define __UINTPTR_TYPE__ long unsigned int
#define __STDC_VERSION__ 199901L
#define __SIZE_TYPE__ long unsigned int
#define __PTRDIFF_TYPE__ long int
#define __WCHAR_TYPE__ int
#define __LONG_MAX__ 9223372036854775807L
#define __INT_MAX__ 2147483647
#define __SIZEOF_POINTER__ 8
#define __SIZEOF_LONG_DOUBLE__ 16
#define __CHAR_BIT__ 8
PRE
;;
*) echo '#include <...> search starts here:';echo ' inc';echo 'End of search list.';;
esac
