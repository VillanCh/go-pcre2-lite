"""Lower the freestanding PCRE2 translation into Go slice operations.

ccgo is only a maintainer tool. Consumers have no ccgo or libc dependency.
The vendored API accepts no general-purpose allocator or function pointers.
Select the reachable functions and statically bind the three possible calls.
"""
import re
import sys
from pathlib import Path

s = Path(sys.argv[1]).read_text()
s = s[s.index('const BSR_DEFAULT'):]
s = re.sub(r'^func __ccgo_fp\(.*?^}\n', '', s, flags=re.S | re.M)
s = re.sub(r'^func init\(\) \{.*?^}\n', '', s, flags=re.S | re.M)
s = re.sub(r'^var __ccgo_ts = .*\n', '', s, flags=re.M)

# The narrow wrapper does not expose alternate allocators, recursion guards,
# general-purpose C callbacks or a callout enumerator.
def direct(m):
    target = m[1]
    if target.endswith('Fmalloc') or target == '__ccgo_fp_private_malloc':
        return 'default_malloc'
    if target.endswith('Ffree'):
        return 'default_free'
    if target.endswith('Fstack_guard'):
        return 'noStackGuard'
    if target.endswith('Fcallout') or target == '__ccgo_fp_callback':
        return 'p2l_bridge_callout'
    raise ValueError(target)

s = re.sub(r'\(\*\(\*func\(\*TLS, [^)]*\) ?\w*\)\(unsafe.Pointer\(&struct\{ uintptr \}\{(.*?)\}\)\)\)', direct, s)
for i, key in enumerate(['default_malloc', 'default_free', 'p2l_bridge_callout'], 1):
    s = s.replace('__ccgo_fp(' + key + ')', str(i))

# The public API does not use all entry points present in upstream .c files.
fn = re.compile(r'^func (\w+)\(.*?^}\n', re.S | re.M)
functions = {m[1]: m[0] for m in fn.finditer(s)}
roots = {'p2l_compile_info', 'p2l_match_callout', 'p2l_match_all',
         'p2l_scratch_new', 'p2l_scratch_free', 'p2l_free', 'p2l_bridge_callout'}
live = set()
while roots:
    key = roots.pop()
    live.add(key)
    calls = set(re.findall(r'\b(\w+)\(tls\b', functions[key]))
    roots |= (calls & functions.keys()) - live
s = fn.sub(lambda m: m[0] if m[1] in live else '', s)

# The nominal flexible arrays never have their declared maximum size. Their
# accesses are already expressed as element offsets, past the fixed header.
assert '.Fovector' not in s
s = re.sub(r'^\s*Fovector +\[131072\]size_t\n', '\n', s, flags=re.M)
addr = r'uintptr\(unsafe.Pointer\(&(\w+)\)\)'
tables = sorted(set(re.findall(addr, s)))
s = re.sub(addr, lambda m: 'addr_' + m[1], s)
s = re.sub(r'\(\*([\w\[\]]+)\)\(unsafe.Pointer\(', r'(at[\1](tls, ', s)
s = re.sub(r'\buintptr\b', 'uint64', s)
s = s.replace('printf(tls,', 'copyMessage(tls,')
assert 'unsafe.' not in s and 'reflect.' not in s and '__ccgo_fp(' not in s

# Make LP64 padding explicit. A 32-bit Go compiler only aligns uint64
# fields to four bytes, but the original offsets must continue to work.
def layout(m):
    sizes = {'BOOL':4, 'PCRE2_UCHAR8':1, 'size_t':8, 'uintptr_t':8,
             'pcre2_memctl':24, 'compile_data':8, 'heapframe':136,
             'class_bits_storage':32}
    rows = m[0].splitlines()
    out = [rows[0]]
    pos, alignment = 0, 1
    def pad(a):
        nonlocal pos
        n = -pos % a
        if n:
            out.append(f'_ [{n}]byte')
            pos += n
    for row in rows[1:-1]:
        if not row.strip(): continue
        field, kind = row.split()
        count = 1
        while kind.startswith('['):
            bound, kind = kind[1:].split(']',1)
            count *= int(bound)
        if kind.startswith('PCRE2_SPTR'):
            width = 8
        elif kind in sizes:
            width = sizes[kind]
        else:
            width = int(re.fullmatch(r'u?int(\d+)(?:_t)?',kind)[1]) // 8
        a = 4 if kind == 'class_bits_storage' else min(width,8)
        alignment = max(alignment,a)
        pad(a)
        out.append(row)
        pos += count*width
    pad(alignment)
    return '\n'.join(out+['}'])
s = re.sub(r'^type \w+ = struct \{\n.*?^}',layout,s,flags=re.M|re.S)

# Hoist repeatedly accessed PCRE2 frame headers. A frame reference changes
# on growth, entry and backtracking; refresh the typed view on every change.
def optimize(m):
    body = m[0]
    name = m[1]
    if name in ('begin_match','end_match'):
        return ''  # Go owns the input binding. No staging or size cutoff.
    if name == '_pcre2_valid_utf_8':
        # RFC 3629 is identical on valid input. Preserve PCRE2's specific
        # error codes and offsets on invalid input.
        return body.replace('{', '{\n if utf8.Valid(tls.view(string1, length)) { return 0 }', 1)
    if name not in ('match','pcre2_match_8'):
        return body
    body = body.replace('(at[match_block_8](tls, mb))','block')
    body = body.replace('(at[pcre2_match_data_8](tls, match_data))','md')
    if name == 'match':
        # PCRE2 computes the growth policy and enforces its own limits.
        # Go can resize the block behind a stable slice coordinate. The
        # frame pointer below is refreshed even when the offset is unchanged.
        for old, new in [
            ('new1 = default_malloc(tls, newsize, md.Fmemctl.Fmemory_data)',
             'new1 = growFrames(tls, md, newsize, usedsize)'),
            ('memcpy(tls, new1, md.Fheapframes, usedsize)', ''),
            ('default_free(tls, md.Fheapframes, md.Fmemctl.Fmemory_data)', ''),
        ]:
            assert body.count(old) == 1, old
            body = body.replace(old, new)
        body = body.replace('(at[heapframe](tls, F))','frame')
        body = body.replace('*(at[PCRE2_SPTR8](tls, F))','frame.Fecode')
        # These are fixed fields, including the match loop's character,
        # counter and maximum. Captures past the header remain dynamic.
        fields = {'PCRE2_SPTR8': {8:'Ftemp_sptr[0]', '8 + 1*8':'Ftemp_sptr[1]', 80:'Feptr'},
                  'size_t': {24:'Flength'},
                  'uint32_t': {56:'Ftemp_32[0]', **{f'56 + {i}*4':f'Ftemp_32[{i}]' for i in range(1,4)}}}
        for kind, offsets in fields.items():
            for offset, field in offsets.items():
                access = f'*(at[{kind}](tls, F + {offset}))'
                assert access in body
                body = body.replace(access, 'frame.' + field)
        body = body.replace('bp := tls.Alloc(48)', '''bp := tls.Alloc(48)
        block := at[match_block_8](tls, mb)
        md := at[pcre2_match_data_8](tls, match_data)
        var frame *heapframe''')
        body, n = re.subn(r'^(\s*F = [^\n]*)$', r'\1\n frame = at[heapframe](tls, F)', body, flags=re.M)
        assert n == 5
        # Collapse the read, post-increment and write of an opcode or
        # subject pointer into direct accesses to that same frame field.
        def increment(m):
            field = 'frame.Feptr' if m[2] else 'frame.Fecode'
            return m[1] + 'v1 = ' + field + '\n' + field + '++'
        body = re.sub(r'^(\s*)v3 = F( \+ 80)?\n\s*v1 = \*\(at\[PCRE2_SPTR8\]\(tls, v3\)\)\n\s*\*\(at\[PCRE2_SPTR8\]\(tls, v3\)\) = \*\(at\[PCRE2_SPTR8\]\(tls, v3\)\) \+ 1$',increment,body, flags=re.M)

    else:
        body = body.replace('(at[pcre2_real_code_8](tls, re))', 'compiled')
        body = body.replace('mb = bp + 120','''mb = bp + 120
        block := at[match_block_8](tls, mb)
        md := at[pcre2_match_data_8](tls, match_data)
        compiled := at[pcre2_real_code_8](tls, re)''')
    # Go cannot open-code defer in these two large functions. Keep
    # stack cleanup in a small wrapper, including for panic unwinding.
    head, rest = body.split('\n', 1)
    size = 48 if name == 'match' else 400
    setup = f'bp := tls.Alloc({size})'
    cleanup = f'defer tls.Free({size})'
    assert rest.count(setup) == rest.count(cleanup) == 1
    args = head.split('(', 1)[1].split(')', 1)[0]
    names = ', '.join(arg.split()[0] for arg in args.split(', '))
    inner = head.replace(name+'(',name+'Body(').replace(args,args+', bp uint64')
    return (f'{head}\n{setup}\n{cleanup}\nreturn {name}Body({names}, bp)\n}}\n\n{inner}\n'
            + rest.replace(setup,'').replace(cleanup,''))

s = fn.sub(optimize, s)
s = re.sub(r'^\s*if 0 != 0 \{\s+goto _\d+\s+\}', '', s, flags=re.M)
s = re.sub(r'^\s*rrc = rrc\n','\n',s,flags=re.M)
for byte in ['PCRE2_UCHAR8','uint8_t']:
    s = s.replace('at[' + byte + '](tls,','octet(tls,')

# Use exact-width Go arithmetic, including non-constant wraparound conversions.
casts = sorted(set(re.findall(r'\b((?:U?int|Int)\w+From\w+)\(',s)))
for cast in casts:
    dst, src = (kind.lower().replace('uintptr','uint64') for kind in cast.split('From'))
    if dst == src and src != 'int32':
        s = s.replace(cast+'(',dst+'(')
    else:
        s += f'\nfunc {cast}(x {src}) {dst} {{ return {dst}(x) }}\n'
# Numeric Unicode tables are dense. Preserve all sparse entries explicitly.
def dense(m):
    rows = m[0].splitlines()
    values=[]
    for line in rows[1:-1]:
        pair=re.fullmatch(r'\s*(\d+):\s*(?:uint(?:16|32)\()?(\d+)\)?,',line)
        if not pair or int(pair[1]) < len(values):
            return m[0]
        values.extend(['0'] * (int(pair[1]) - len(values)))
        values.append(pair[2])
    lines=[', '.join(values[i:i+16])+',' for i in range(0,len(values),16)]
    return '\n'.join([rows[0]]+lines+['}'])
s = re.sub(r'^var _pcre2_ucd_stage[12]_8 = .*?^}', dense, s, flags=re.M|re.S)

print('// Code generated by tools/gopcre/generate.sh from PCRE2 10.47 with ccgo/v4 v4.32.5. DO NOT EDIT.')
print('// See THIRD_PARTY_LICENSES/PCRE2-LICENSE and upstream notices below.')
print('//go:build !cgo\n\npackage pcre2lite\n')
print('import "unicode/utf8"')
print('const __ccgo_ts uint64 = 1 << 32')
for n, name in enumerate(tables, 2):
    print(f'const addr_{name} uint64 = {n} << 32')
print(f'const staticEnd = {len(tables)+2}')
print('func init() {')
print('staticBlocks[1] = []byte(__ccgo_ts1)')
for name in tables:
    print(f'staticBlocks[addr_{name}>>32] = blockOf(&{name})')
print('}')
print(s)
