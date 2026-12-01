# benchmark_node_stream

libatbus-go 的节点层吞吐压测工具，对应 C++ libatbus 的 `benchmark_node_stream_send` / `benchmark_node_stream_recv` 及其矩阵脚本。报告格式、统计口径与 C++ 一致，两边的数字可以直接对比；压测报告见 [docs/Benchmark.md](../../docs/Benchmark.md)。

一个二进制，五个子命令：

| 子命令 | 作用 |
|---|---|
| `send` | 一个发送节点：向接收端全速发送固定包长的 data-transform 消息 |
| `recv` | 一个接收节点：统计收到的消息，每秒采样一次 |
| `pair` | 单节点对矩阵：每个“加密 × 压缩 × 包长”组合启动一对收发进程 |
| `multinode` | 多节点矩阵：1 个接收端 + N-1 个发送端，星型连接 |
| `report` | 汇总结果目录，输出 CSV、Markdown 表格和 SVG 图表 |

## 构建

```bash
# 在被测机上
go build -o benchmark_node_stream ./tools/benchmark

# 交叉编译（例如在 Windows 上为 Linux 构建，目标机不需要 Go）
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -ldflags "-X main.buildRevision=$(git rev-parse --short HEAD)" \
  -o benchmark_node_stream ./tools/benchmark
```

工具只依赖 libatbus-go 自身的依赖，纯 Go，没有 cgo。

## 运行

```bash
BIN=./benchmark_node_stream

# 单节点对基线：22 种组合 × 5 种包长，每组 15 秒
$BIN pair -out results/linux_pair -duration 15s -address ipv4://127.0.0.1:15100

# 多节点互联：2 / 10 / 100 / 1000 节点 × 20 种组合 × 6 种包长，每组 10 秒
$BIN multinode -out results/linux_multi -duration 10s -port-base 15000 -pin

# 汇总；-pair / -multinode 可重复。每次调用生成一组对比（-compare <a>:<b>，缺省取前两个
# -pair 目录），下面以默认 GOGC 对 GOGC=800 为例
$BIN report -out report -pair results/linux_pair=linux -pair results/linux_gogc800=gogc800 \
  -multinode results/linux_multi

# 原始结果目录不在了：只从归档的汇总 CSV 重新出图
$BIN report -out report -pair-csv docs/benchmark/latest/summary.linux.csv=linux \
  -multi-csv docs/benchmark/latest/multi_summary.linux.csv=linux
```

常用的筛选与调节选项（`$BIN <子命令> -h` 查看全部）：

| 选项 | 说明 |
|---|---|
| `-combos` | `all`，或 `crypto\|compression` 键的逗号列表，例如 `"none\|none,aes-128-gcm\|zstd"` |
| `-sizes` | 逗号分隔的包长（字节） |
| `-nodes` | 多节点的节点数列表 |
| `-send-buffer` | 发送端模拟的发送缓冲区上限（字节），0 为默认 8 MB |
| `-env` | 传给每个子进程的额外环境变量，例如 `"GOGC=800"` |
| `-cpu` | 角色进程绑定的 CPU（仅 Linux），可以是一个（`0`）、一个范围（`0-3`）或列表（`0,2,4-7`） |
| `-pin single-core`（`pair`） | 收发进程各绑一个 CPU 并设 `GOMAXPROCS=1`，用于和 C++ 的单线程事件循环对比 |
| `-pin`（`multinode`） | 接收端独占 `-recv-cpus`（默认 `0-3`，`GOMAXPROCS` 取其个数），发送端轮流使用 `-send-cpus`（默认 `4-11`，`GOMAXPROCS=1`） |
| `-min-avail-mb` | 多节点的内存保护：系统可用内存低于这个值时停掉该组的发送端（默认 512） |
| `-address` / `-send-address` | 接收端 / 发送端的监听地址；TCP 默认发送端用接收端端口加一，Unix socket 两者都要给 |
| `-force` | 重跑已经完成的组合；默认跳过结果完整的组合，矩阵可以中断后续跑 |
| `-rerate`（`multinode`） | 不运行：按当前规则对 `-out` 里已有的结果重新评级，重写各组的 `facts.json`（评级规则修正后用） |
| `-pair-csv` / `-multi-csv`（`report`） | 用 `report` 之前写出的汇总 CSV 代替结果目录，`<file>[=<label>]`，可重复；只重新出图，不写 CSV 和表格 |
| `-heap-profile-dir` / `-heap-profile-every`（`recv`、`send`） | 每隔一段时间把堆剖析写成目录下的 `heap-<秒>.pprof`，用来区分内存泄漏和堆只是大，见下文“内存诊断” |
| `-heap-profile-every`（`multinode`） | 给接收端和前 3 个发送端打开上面的堆剖析，文件写进该组结果目录的 `heap/` 和 `heap_send_<n>/` 下；0 为关闭 |

多节点的端口段必须低于内核临时端口范围（`/proc/sys/net/ipv4/ip_local_port_range`），否则发送端监听的端口会被出站连接占用；工具会检查并拒绝。

## 统计口径

- **QPS 与吞吐量**只看接收端样本。单节点对基线丢弃前 2 秒预热以及空闲、不完整的样本（低于峰值 20% 或间隔不足 0.2 秒），其余样本按实际覆盖时长取加权中位数；多节点取达到峰值 80% 的样本作为稳定阶段。
- **尾部样本不计入。** 发送端停止后接收端只是在清空积压，而且独占全部 CPU，每秒计数会高于稳定阶段。接收端记下首个连接关闭的时刻，跨过这个时刻的样本标为 `tail`，两条规则都不使用它们。
- **CPU 占比**是整个进程的 user + system 时间占比，以单核为 100%。Go 的节点由 I/O 协程和节点循环多个线程协作，收发两端的占用都可能超过 100%。
- **吞吐量**按应用层原始负载字节计，`1 KB = 1024 B`。
- 多节点的一组只有在接收端和全部发送端都写了报告、稳定阶段不少于 3 秒、稳定阶段开始后接收端没有停滞（没有低于峰值 20% 的样本）、可用内存没有低于 `-min-avail-mb` 时才计入。停滞出现在上千个发送端超订几个核的 zstd、zlib 负载上：接收端有几秒几乎收不到数据，发送端退出后积压才到达，这样的运行不代表稳态。

## 实现上需要知道的几点

- **等待事件而不是轮询。** libatbus-go 没有阻塞的 `poll()`。两个角色都在 io_stream 连接上注册连接级回调，I/O 协程把事件入队后唤醒节点循环；轮询会在空闲时烧满一个核，固定睡眠则会拖慢每一条消息。
- **发送端用“在途消息数”模拟字节上限。** Go 版通道按帧数（1024）限制发送队列，`SendBufferSize` 不参与限流，300 KB 的消息会让发送端在用户态压住 300 MB 才收到 `BUFF_LIMIT`。工具按 `-send-buffer` 折算出在途上限，在它处停下等待写入完成通知，效果等同于 C++ 的字节上限。
- **多节点的接收端 backlog 要按 `2N + 512` 给。** libatbus-go 用 `BackLog` 限制握手中的连接数，每个发送端有 ctrl 和 data 两条连接；C++ 的 `N + 128` 不够用。
- **多节点要绑核。** 压缩类负载的发送端是 CPU 密集的，几百个不绑核的发送端会把接收端饿着，测出来的是调度的结果。`-pin` 把接收端和发送端分在两组 CPU 上。
- **发送端先注册并在 gate 文件前等待**，全部就绪后同时开始发送，避免先到的发送端被接收端的建连拖慢。
- **收尾时保留 300 ms 继续处理事件。** 带着 ping/pong 等未读数据关闭 socket 会让内核发 RST，接收端尚未读走的尾部数据会丢失。

## 输出

每个组合一个目录（`<crypto>__<compression>__<size>`，多节点带 `n<nodes>__` 前缀），内含：

| 文件 | 内容 |
|---|---|
| `recv.json` / `send.json` | 两个角色的报告：配置、协商结果、总量、CPU、峰值内存、Go 运行时（GC 次数、GC CPU 时间、累计分配量）、逐秒样本（含 RSS、私有内存 `private_kb`、`heap_alloc_kb`、GC 后的存活堆 `heap_live_kb`、堆目标 `next_gc_kb`、`heap_sys_kb` 等堆内存字段） |
| `facts.json` | 运行器看到的事实：退出码、耗时、可用内存下限、绑核情况、是否计入统计及原因 |
| `*.log` | 进程输出（`-quiet` 下只有错误） |

`report` 子命令在输出目录生成 `summary.<label>.csv`、`multi_summary.<label>.csv`、`pair_<label>.md`、`multinode_<label>.md`、`compare_<a>_vs_<b>.md` 和 SVG 图表；未计入统计的运行列在 `*_invalid.md`。

图表的画法：

| 文件 | 内容 |
|---|---|
| `line-*-platforms.svg` | 各 `-pair` 目录的无加密无压缩基线画在一张图里（各平台、各配置） |
| `line-<throughput\|qps>-<label>.svg` | 一个 `-pair` 目录的全部加密与压缩组合画在一张大图里，横轴为包长、纵轴为对数刻度；压缩算法用颜色区分，加密算法用线型和标记区分 |
| `line-*-<a>-vs-<b>.svg` | 两个目录的对比：共同的组合画在一张大图里。同一种组合同色，加密算法用标记区分，实线是前一个目录（`-compare <a>:<b>` 的 `a`），虚线是后一个目录 |
| `multinode-*-baseline.svg` | 多节点无加密无压缩的聚合速率随互联节点数的变化，每个包长一条线 |
| `multinode-*-combos-n<最大节点数>.svg` | 最大节点数下全部组合画在一张大图里，横轴为包长 |
| `multinode-*-node-count.svg` | 各组合、各包长的聚合 QPS（或吞吐量）随互联节点数的变化，每个包长一个面板，纵轴为对数刻度，取绝对值 |

吞吐量的刻度按二进制单位取整（`100.0 MB/s`、`1.00 GB/s`），QPS 的刻度按十进制取整。

## 内存诊断

进程 RSS 大不等于内存泄漏。逐秒样本里的堆字段把两种情况分开：

- `heap_live_kb` 是上一次 GC 之后仍然存活的对象。泄漏的表现是它随时间或处理的消息数**持续增长**；只是堆大的表现是它在流量稳定后**保持水平**，连接断开后随之下降。
- `next_gc_kb` 是下一次 GC 的触发点，默认 `GOGC=100` 时约为存活堆的 2 倍；`heap_alloc_kb` 在存活堆和这个触发点之间来回摆动，RSS 跟着这个摆动的高点走。
- `heap_sys_kb` 与 `heap_released_kb` 之差是运行时留在手里的堆内存，RSS 主要由它构成。
- `private_kb` 是进程不与其他进程共享的常驻内存（Linux 取 `smaps_rollup` 的私有部分，Windows 取提交的私有内存）。成百上千个相同的进程一共占了多少要看它：RSS 会把共享的二进制页在每个进程里再算一遍。`runtime.total_alloc_bytes` 除以消息数是每条消息的分配量。

要看存活的是什么对象、每条消息分配了多少，给 `recv` 或 `send` 加 `-heap-profile-dir <dir>`（多节点用 `-heap-profile-every`），它每隔 `-heap-profile-every`（默认 10 秒）先强制一次 GC 再写一份 `heap-<秒>.pprof`，所以每份都是当时真正的存活堆：

```bash
go tool pprof -top -inuse_space heap-030.pprof                      # 谁占着存活堆
go tool pprof -top -inuse_space -base heap-015.pprof heap-090.pprof   # 两个时刻之间存活堆的变化
go tool pprof -top -sample_index=alloc_space heap-030.pprof          # 累计的分配量按调用站点分
```

要看连接反复建立和断开时内存是否释放，给 `recv` 加 `-stay-open`：最后一个连接断开后不退出，空闲满 `-idle-exit` 才结束，中间可以一轮一轮地启动 `send`。

## 测试

```bash
go test ./tools/benchmark/
```

覆盖负载生成器（与 C++ 的压缩率对照）、稳态统计（含尾部样本和停滞规则）、矩阵枚举、CPU 列表解析、多节点结果的重新评级、图表的坐标轴与从汇总 CSV 出图，以及在进程内跑一对收发节点的端到端用例。
