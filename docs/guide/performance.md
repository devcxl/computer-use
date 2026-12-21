# MCP 调用性能分析与加速优化

> **实施状态更新**：本文档最初基于 v0.1 早期单步 MCP 日志（98 s / 14 次调用）提出 P0 / P1 / P2 优化方向。目前 **P0、P1 及 P2 核心项均已落地**（包括 `desktop_sequence`、`zoom`、`active_window_bounds`、自适应 `Waiter`、可选 `PreserveClipboard`、unchecked `FakeInput`、MIT-SHM 零拷贝截屏、并行 X11 查询，以及内嵌 ONNX PP-OCRv4 + OmniParser 图标检测 + AT-SPI2 + `click_near` + Set-of-Mark `mark_id`）。当前最新用法请参阅 [MCP 模式接入指南](./mcp) 与 [语义定位、图标检测与 AT-SPI2](./semantic-locate)。

本文基于一次真实任务（通过 computer-use MCP 打开微信并给「文件传输助手」发送「你好」）的 `session.jsonl` 审计日志，拆解 MCP 调用耗时构成，并给出可落地的加速方向。

> 测试配置：`-coord-scale grid_1000 -max-dim 1024 -grid`，显示器 2560×1440。

## 1. 结论

**慢在模型回合，不在 MCP Server。**

| 指标 | 实测 |
|---|---|
| 任务总耗时（首次 `desktop_state` → 最后 `enter` 返回） | **约 98 s** |
| MCP Server 自身累计耗时 | **4.37 s（4.5%）** |
| 两次调用之间的模型回合间隔累计 | **93.5 s（95.5%）** |
| `desktop_state` 服务端耗时 | 17–70 ms |
| `desktop_action` 服务端耗时 | 561–788 ms（其中 `wait_ms` 453–655 ms） |
| 单次模型回合间隔 | 4.7–13.7 s（平均约 7 s） |
| 同一回合内连续发出的两个 tool call 间隔 | **0.24 s** |

本次 14 次调用中，每个带图 call 都会触发一次「图片 prefill + 推理 + 生成 tool_call」。因此：

- **P0：减少回合数、减少每次回传的图片 token**（收益数十秒级）；
- **P1：压缩服务端单次调用的固定 sleep 与进程开销**（收益百毫秒级，顺手可做）。

## 2. 一次调用的完整链路

```mermaid
flowchart LR
    A[LLM 收到工具列表 + 历史截图] --> B[生成 tool_call]
    B --> C[stdio JSON-RPC 到 MCP Server]
    C --> D[execMu 串行加锁]
    D --> E[查光标/活动窗口 + 安全门禁]
    E --> F[CapturePrimary 抓取前置帧 2560x1440]
    F --> G[执行 XTEST / 剪贴板文本注入]
    G --> H[Waiter：固定 sleep + 轮询截图帧差]
    H --> I[缩放 / 网格 / JPEG 编码 / base64]
    I --> J[返回 text + image 给 LLM]
    J --> A
```

其中 A→B→J 是主要成本；G→I 合计不到 1 s。

## 3. P0：直接砍回合数（收益最大）

| 优化 | 做法 | 预期收益 |
|---|---|---|
| **批量动作工具** | 新增 `desktop_sequence`，一次提交 `[click, type, enter]` 动作数组；服务端逐个过安全策略执行，中间不截图、不做完整稳定等待，只在最后返回一张截图和各步 outcome | 本次任务 14 次调用可压缩到 3–4 次，节省约 60–70 s；消除步骤间的模型回合 |
| **图片按需返回** | 中间步骤传 `include_screenshot: false`（已支持）；可进一步让 `type` / `key` / `wait` 默认不返图，或在序列中只返最后一张 | 每少一张 1024×576 JPEG，就少一次图片 prefill；历史截图会累积进后续每轮上下文，收益随回合数放大 |
| **降低图片规格** | `-max-dim` 1024 → 896/800，`-jpeg-quality` 80 → 65；`opencode.json` 中默认去掉 `-grid`，需要精确定位时单次传 `grid: true` | 减少图片 token；网格叠加还额外增加绘制开销和画面冗余信息 |
| **不要重复调 `desktop_state`** | `desktop_action` 返回值本身就带动作后的截图；只有看不清时才再截屏。本次 7 次 state 中有 2 次 crop 选错区域，白耗约 17 s 模型回合 | 调整 server instructions 与工具描述即可 |
| **更友好的裁剪接口** | 现有 `crop_x/y/w/h` 为绝对坐标，模型容易算错。可增加 `zoom: {x, y, radius}` 居中放大；并在 `statePayload` 中返回**活动窗口的几何位置和尺寸**（当前只有 `window_id` / `title` / `wm_class`），让模型有依据地裁剪 | 减少反复试错 |

## 4. P1：服务端单次调用加速

| 位置 | 现状问题 | 优化方向 |
|---|---|---|
| `internal/runtime/waiter.go` | 固定 `InitialWait=200ms`（`enter` / `double_click` 为 400ms），再要求连续 2 次 `PollInterval=100ms` 稳定才返回，最小等待即 400–600 ms，实测 453 / 655 ms 正来源于此 | 动作后 30–50 ms 首次采样；轮询间隔缩到 30–50 ms；按动作类型自适应（`type` / `key` 多数无动画，一次稳定采样即可）；`MaxWait` 对非动画动作从 2s 降到 600–800 ms，避免 `still_changing` 拖满 |
| 等待机制 | 固定 sleep + 截图轮询盲等 | 根本方案是监听 **XDamage** 重绘事件，事件驱动判断画面稳定 |
| `internal/input/text.go` | `type` 服务端耗时 788 ms ≈ 454 ms wait + 334 ms 注入开销：xsel 进程 fork 3 次（备份、写入、恢复）+ 30 ms + 180 ms sleep | 剪贴板备份/恢复改为可选（默认关闭）；或以常驻进程持有 CLIPBOARD selection，避免反复 fork xsel；缩短或去掉 `PasteSettle`，让 Waiter 从粘贴后立刻开始等 |
| `internal/x11/xtest.go` | `Click` 固定 15+25 ms；`Key` 每个修饰键 10 ms + 20 ms + 15 ms；`Scroll` 每步 15 ms（最多 50 步 = 750 ms）；每次 `FakeInputChecked().Check()` 都是一次往返 | 改用 unchecked `FakeInput` + 末尾一次 Sync；move/press/release 连续发送，等待降到 3–5 ms |
| `internal/x11/capture.go` | 每次动作前都抓完整 2560×1440（约 14.7 MB）并做 BGRX→RGBA 转换；轮询每帧重复；帧差在原尺寸上计算 | 可选 XShm 抓屏；帧差在缩略图（如 640 宽）上计算；同一回合批量动作之间可复用前帧 |
| `internal/mcpserver/server.go` | `CapturePrimary` 与 `ActiveWindow` / `CursorPos` 串行；网格叠加整图 copy；编码与审计写入串行 | 独立 X 请求并行；编码与审计写入并行。单次收益约 10–20 ms |

## 5. P2：更高层的加速思路

- **元素级定位**：返回窗口内可交互元素（AT-SPI 无障碍树或 OCR 文本框 + 坐标），让模型直接 `click_text("发送")`，比看图算坐标更准更快。微信这类 Qt/自绘界面覆盖可能不全，适合做渐进增强。
- **约束模型行为**：在工具描述和 server instructions 中明确「批量动作优先、不要每步 state」，减少模型自行犹豫带来的思考 token 与轮次。

## 6. 优先级建议

- 只做服务端 P1：单次动作从约 700 ms 降到约 200 ms，14 次共省约 3 s，体感有限；
- 优先做 P0（批量动作 + 图片按需返回 + 降低图片规格）：同类任务有望从约 98 s 压到约 20 s 以内。
