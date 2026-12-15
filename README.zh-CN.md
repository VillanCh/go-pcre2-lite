# go-pcre2-lite

[![CI](https://github.com/VillanCh/go-pcre2-lite/actions/workflows/ci.yml/badge.svg)](https://github.com/VillanCh/go-pcre2-lite/actions/workflows/ci.yml)
[English](README.md) · **简体中文** · [迁移指南](MIGRATION.md) · [更新记录](CHANGELOG.md)

在 Go 中使用 **PCRE2 10.47**，支持前后行断言、反向引用、命名组和可变长后行断言。原生和无 cgo 构建使用相同的 8 位解释器、Unicode 表和匹配限制，均关闭 PCRE2 JIT，无需安装系统 PCRE2。

从 v0.3.0 开始，关闭 cgo 时使用纯 Go 移植版。v0.2.0 使用 WebAssembly。建议复用编译结果，通过 `MatchRecords` 或 `MatchBatch` 批量验证独立记录。两种后端的吞吐取决于表达式和输入分布。详见[性能实测](#性能实测)。

## 安装

需要 Go 1.22 或更新版本。

```sh
go get github.com/VillanCh/go-pcre2-lite@v0.3.1
```

| 构建方式 | 后端名称 | 运行条件 |
|---|---|---|
| `CGO_ENABLED=1` | `cgo` | 构建时需要 C99 编译器，PCRE2 源码随应用一起编译 |
| `CGO_ENABLED=0` | `go` | 只需 Go。编译器、解释器和 Unicode 表都从仓库中的 Go 源码直接构建。 |

通过 `pcre2.Backend` 或 `regexp2.Backend` 查看当前后端，`pcre2.Version()` 返回引擎版本。两种构建的 Go 依赖均只有标准库，无需虚拟机、动态库或自定义构建标签。

## 选择接口

| 场景 | 推荐入口 |
|---|---|
| 判断单个字符串或字节切片是否命中 | `MatchString`、低层 `Match`、兼容层 `MatchBytes` |
| 在一条输入中遍历捕获组 | 低层 `Find`、`FindAll`、`NewIter` |
| 复用单次捕获的字节区间 | 低层 `FindInto(dst, input, start)` |
| 仅获取所有匹配位置或数量 | 低层 `FindAllIndexInto(dst, input, limit)` 或 `Count(input, limit)` |
| 批量验证分散的字节切片 | 两个包均提供 `MatchBatch(dst, records)` |
| 批量验证连续缓冲区中的记录 | 两个包均提供 `MatchRecords(dst, data, ends)` |
| 获取单条输入的字节区间 | 兼容层 `FindAllByteIndex` 或 `FindAllByteIndexInto` |
| 使用 rune 下标、模板替换或 ECMAScript 语义 | [regexp2 兼容层](#regexp2-兼容层) |

### 独立记录批量匹配

```go
package main

import (
    "fmt"
    "log"

    pcre2 "github.com/VillanCh/go-pcre2-lite"
)

func main() {
    re := pcre2.MustCompile(`(?<=id=)[0-9]+$`, pcre2.CompileOptions{
        UTF: true, MatchLimit: 100_000,
    })
    defer re.Close()

    data := []byte("id=42noneid=7")
    ends := []int{5, 9, 9, 13} // "id=42", "none", "", "id=7"
    dst := make([]bool, 0, len(ends))
    hits, err := re.MatchRecords(dst, data, ends)
    if err != nil {
        log.Fatalf("record %d: %v", len(hits), err)
    }
    fmt.Println(hits) // [true false false true]
}
```

每个结束位置均为相对 `data` 起点的字节偏移，区间左闭右开。首条从零开始，相邻结束位置相等表示空记录。结束位置倒退或越界时返回 `ErrBadOffset`。最后一个结束位置之后的字节不参与匹配。锚点、后行断言和捕获均受本条记录的边界约束。

已有分散切片时，可直接使用 `hits, err := re.MatchBatch(dst, records)`。两种批量接口都从 `dst[:0]` 开始写，优先复用已有容量。结果在调用方复用该存储前有效。遇到第一个错误时返回成功前缀，出错记录的下标为 `len(hits)`。并发工作线程应各自持有结果缓冲。

**在 minirehs 一类项目中使用**，可以先按编译好的表达式对候选记录分组，保留候选序号与原始记录 ID 的对应关系。上游扫描器已提供连续缓冲和边界时直接调用 `MatchRecords`，分散记录调用 `MatchBatch`，单条候选调用 `MatchBytes`。需要位置时，再对命中记录调用 `FindAllByteIndexInto`，给每个结果加上该条记录的起始偏移。一次批量调用只执行一条表达式，下游需显式接入批量接口。

### 遍历单条输入的捕获组

```go
re := pcre2.MustCompile(`(?<key>\w+)=(?<value>\d+)`, pcre2.CompileOptions{UTF: true, UCP: true})
defer re.Close()
it := re.NewIter([]byte("x=1 y=22"), 0, 0)
for m := it.Next(); m != nil; m = it.Next() {
    fmt.Println(m.Groups[0], m.GroupString(2))
}
if err := it.Err(); err != nil {
    log.Fatal(err)
}
```

低层 API 使用左闭右开的**字节区间**。未参与的分组用 `SpanUnset` 标识。捕获内容引用原始输入，迭代和读取结果期间应保持输入不变。公开 UTF 迭代器首次需要续批时会复制并重新校验一次，保护后续扫描。`FindAll` 在一次扫描中复用 UTF 校验结果，遵循 PCRE2 全局空匹配推进规则。上限为正时限制预读，为零时不匹配，为负时读取全部。出错前已完成的匹配仍可读取。

### 只取需要的结果

v0.3.1 在低层包提供三种入口。只需要数量时直接调用 `Count`。需要组 0 的位置时复用 `[][2]int`。要读取单次匹配的全部捕获组时复用 `[]pcre2.Span`。以下示例分别展示三种用法，实际调用时按需选择一种。

```go
re := pcre2.MustCompile(`([a-z]+)=([0-9]+)`, pcre2.CompileOptions{})
defer re.Close()
input := []byte("x=1 y=22")
groups := make([]pcre2.Span, 0, 3)
indices := make([][2]int, 0, 2)

groups, err := re.FindInto(groups, input, 0)
if err != nil {
    log.Fatal(err)
}
fmt.Println(groups) // [{0 3} {0 1} {2 3}]
indices, err = re.FindAllIndexInto(indices, input, -1)
if err != nil {
    log.Fatal(err)
}
fmt.Println(indices) // [[0 3] [4 8]]
n, err := re.Count(input, -1)
if err != nil {
    log.Fatal(err)
}
fmt.Println(n) // 2
```

两个 `Into` 方法从 `dst[:0]` 写起。请保存返回的切片，每个 goroutine 使用独立的缓冲区。结果只含字节偏移，不引用输入。`FindInto` 在未命中或出错时返回长度为零的切片。`Count` 和 `FindAllIndexInto` 沿用 `FindAll` 的上限、出错前缀和空匹配重试规则。例如 `(?:|x)` 在 `x` 上依次得到 `[0,0)`、`[0,1)`、`[1,1)`，共三次。

## regexp2 兼容层

```go
import regexp2 "github.com/VillanCh/go-pcre2-lite/regexp2"

re := regexp2.MustCompile(`(?<word>\w+)`, regexp2.None)
defer re.Close()
m, err := re.FindStringMatch("汉字 example")
if err == nil && m != nil {
    fmt.Println(m.Index, m.Length, m.GroupByName("word").String()) // 0 2 汉字
}
out, err := re.Replace("hello", "<${word}>", -1, -1) // <hello>
spans, err := re.FindAllByteIndexInto(nil, []byte("汉字 example"), -1)
spans, err = re.FindAllByteIndexInto(spans[:0], []byte("next"), -1)
```

`Match.Index` 和 `Length` 按 rune 计数。字符串起点参数与两种字节索引 API 按字节计数。兼容层把非法 UTF-8 规范化为 U+FFFD，低层 UTF 模式返回 `ErrBadUTF`。兼容层在空匹配后推进一个 rune。PCRE2 按从左到右的顺序给分组编号，重复捕获只保留最后一次，重复命名组按顺序选择首个参与的分组。不支持从右向左扫描和按墙钟时间超时。替换依赖前请查看[迁移说明](MIGRATION.md)。

## 生命周期与资源限制

- 表达式编译一次即可跨 goroutine 共享。每个迭代器及其结果链包含可变扫描状态，应由单个 goroutine 使用。
- `SetMatchLimits` 和 `UnmarshalText` 成功时整体切换配置。已有扫描和按需读取的捕获继续使用原版本。重复设置相同限制不重编译。
- 所有扫描结束后调用 `Close()` 显式释放当前程序和静态断言。重复调用安全。旧程序由垃圾回收器回收，原生表达式另有 finalizer 释放 C 资源。
- `MatchLimit` 和 `DepthLimit` 限制每次 PCRE2 匹配的工作量。零使用库默认值。应显式处理 `ErrMatchLimit` 和 `ErrDepthLimit`，并独立控制输入长度及批量数量。一次扫描的总时长不受单次匹配限制保证。
- 原生后端每条表达式最多保留 16 个工作区，每个空闲工作区的回溯帧上限为 64 KiB。短输入复制到用后清零的 C 缓冲区，长输入和回调仅在调用期间借用原始字节。
- 纯 Go 后端跨 goroutine 共享编译结果，直接读取输入。工作区归还前清除输入和程序引用，最多保留 64 KiB 回溯帧。深度回溯临时使用独立的 `sync.Pool`，单块超过 2.5 MiB 时不放回池中。这个上限仅适用于单块，多个并发调用可以占用更多内存。GC 可以清理闲置缓冲区。每个存储块和单条输入都必须小于 4 GiB 且能放入 Go 切片，过大时返回 `ErrNoMemory`。

## 性能实测

### v0.3.1 的分配开销

在 Apple M1 Ultra、Go 1.22.12 上单核运行，交替使用两个捕获组数量不同的预编译表达式并设置匹配上限。纯 Go 后端每两次匹配的 Go 堆分配从 v0.3.0 的 42,433 字节、6 次降至预热后的 0 字节、0 次。键值对示例中，两种后端使用 `Find` 每次分配 96 字节，使用容量充足的 `FindInto` 测得 0 字节。

批量读取 48 万个位置时，64 位系统上的 `[][2]int` 需要 7.68 MB 的结果空间。跨调用复用这个切片可以避免反复申请内存。只用 `Count` 则无需保存这 48 万个位置。以上分配量不包括预先创建的结果缓冲区和 C 分配，不能用来推算进程峰值内存。

### v0.3.0 的吞吐和耗时

Apple M1 Ultra、macOS 15.7.4 arm64、Go 1.22.12，单核运行。每轮 300 ms，取 5 轮中位数。输入和结果缓冲均提前准备。批量场景使用 UTF 模式 `^(?:x+|汉+)$`，每批 1,024 条记录。混合输入每 8 条中有一条长 1,024 字节。

| 吞吐，万条/秒 | 后端 | 预编译逐条 | MatchBatch | MatchRecords |
|---|---|---:|---:|---:|
| 短记录全命中 | cgo | 729 | 1,370 | 1,595 |
| 短记录全命中 | 纯 Go | 3,021 | 3,190 | 3,162 |
| 每 16 条命中 1 条 | cgo | 1,015 | 3,004 | 4,685 |
| 每 16 条命中 1 条 | 纯 Go | 3,590 | 3,867 | 3,849 |
| 长短混合 | cgo | 390 | 485 | 569 |
| 长短混合 | 纯 Go | 1,705 | 1,771 | 1,733 |
| token 后行断言，每 8 条命中 1 条 | cgo | 425 | 561 | 617 |
| token 后行断言，每 8 条命中 1 条 | 纯 Go | 1,722 | 1,890 | 1,789 |

短记录场景中，原生后端的三条路径每批分别跨越 cgo 边界 1,024 次、16 次和 1 次。复用输出后，两种后端的三种接口在稳定运行时均为零 Go 堆分配。专门拼接连续缓冲区会引入额外复制。

| 场景 | cgo | 纯 Go |
|---|---:|---:|
| 编译并关闭命名键值对 | 1,389 ns | 4,243 ns |
| 复用键值对，短输入命中 | 165 ns | 52 ns |
| 同一输入，匹配上限为 10,000 | 166 ns | 325 ns |
| Unicode 属性匹配 | 161 ns | 259 ns |
| 递归匹配 | 324 ns | 955 ns |
| 3 万条 UTF 结果 FindAll | 1.77 ms | 0.63 ms |
| 48 万条 UTF 结果 FindAll | 37.02 ms | 6.70 ms |
| 连续缓冲区 token 索引，复用输出 | 259.7 µs | 47.7 µs |

[纯 Go 快速路径](internal/pcre2lite/direct.go) 在编译后读取 PCRE2 指令，直接执行部分字面量、字符类、占有式重复和断言。反向引用、递归、显式资源上限、回调和未覆盖的指令都走完整 Go 解释器。设置匹配上限会改变执行路径，建议按生产环境的实际配置测试。

键值对使用 `(?<key>[a-z]+)=(?<val>[0-9]+)` 匹配 `foo=123`。UTF 扫描使用 `.` 匹配重复的 ASCII 字节。单个字面量或点号的无限制扫描可以先计数再分配结果切片。48 万条结果的纯 Go 测试累计分配约 30.7 MB，捕获区仍按小批次分配。

设定 `CGO_ENABLED` 后可分别复测两种后端。

```sh
go test -run '^$' -bench '^(BenchmarkReuse|BenchmarkAlternateCaptures)$' -benchmem -cpu=1 -count=5 -benchtime=300ms .
go test -run '^$' -bench '^BenchmarkMatchBatch$/^(hit|sparse|mixed)$/^1024$/|^BenchmarkRecordVerifier$|^BenchmarkScan$/^UTF$/^(30000|480000)$|^BenchmarkInterpreter$|^BenchmarkCompileAndReuse$' -benchmem -cpu=1 -count=5 -benchtime=300ms .
go test -run '^$' -bench Parallel -benchmem -cpu=1,4,8,16 -count=3 -benchtime=300ms .
```

## 测试与重新生成

```sh
CGO_ENABLED=1 go test ./...
CGO_ENABLED=1 go test -race ./...
CGO_ENABLED=0 go test ./...
tools/verify-generated/verify.sh
tools/gopcre/compare.sh
```

两种构建均执行相同的行为测试和 PCRE2 10.47 官方语料检查，包含 931 条字节和 1,504 条 UTF 首次匹配用例。因可变长后行断言上限从 255 提高到 65,535，保留一条明确的编译差异。ECMAScript 回调仅操作捕获副本，由[带版本检查的解释器补丁](tools/generate-pcre2lite/capture-10.47.patch)在回调成功后提交变更。

[Go 源码生成器](tools/gopcre/generate.sh) 通过 ccgo/v4 v4.32.5 转换同一套含捕获补丁的 PCRE2 源码，将函数指针改成直接调用，将地址改成 Go 切片的块号和偏移。[Go 存储实现](internal/pcre2lite/storage.go) 管理缓冲区，通过 `unsafe` 在边界检查后访问不含指针的结构体。只有重新生成源码时才需要 Python 3 和 ccgo 工具链（CI 使用 Go 1.25.10）。CI 逐字节校验生成结果。应用构建只要求 Go 1.22 或更新版本。

## 许可

PCRE2 的许可信息见[第三方声明](THIRD_PARTY_LICENSES/)。仓库目前尚未为项目原创的 Go 代码和封装代码指定独立许可证。
