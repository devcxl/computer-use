# MCP 调用性能分析与优化实践

本文记录基于真实桌面任务审计日志（`session.jsonl`）总结出的 MCP 性能瓶颈结论、已落地的全套优化项及当前实测表现。

## 1. 核心瓶颈结论

多次真实复杂任务日志（微信发消息 98 s / 14 次、B 站发文 586 s / 44 次、new-api → B 站 355 s / 45 次）反复验证了同一条规律：

**耗时 93%–98% 来自外部 VLM 的模型往返回合，而非本地 MCP 服务端。**

| 基准任务（优化前日志） | 总耗时 | 工具调用 | 服务端执行占比 | 模型回合间隔占比 |
|---|---:|---:|---:|---:|
| 微信发送消息（v0.1 单步模式） | 98 s | 14 次 | 4.5%（4.4 s） | **95.5%** |
| B 站创作中心图文发布（优化前） | 586 s | 44 次 | 1.9%（11.3 s） | **98.1%** |
| new-api 建 Key → B 站发文（仅 OCR、无 `click_near`/OmniParser） | 355 s | 45 次 | 6.3%（22.3 s） | **93.7%** |

因此，性能优化的第一准则是**压低模型往返回合数与减少定位试错**，其次才是压缩服务端单次调用的固定耗时。

## 2. 已落地的 P0 优化（直接砍回合数）

| 优化项 | 当前实现 | 解决的痛点 |
|---|---|---|
| **批量动作序列** | `desktop_sequence` 支持一次提交 1~20 步原子动作（含 `activate` / `click_text` / `click_near` / `wait_for_text` / `wait_for_change`），中间不返图，支持步级 `expect_change: true` 失败即停 | 将多步「点击 → 输入 → 回车 → 等待」从 4–6 轮压成 **1 轮** |
| **内嵌三源本地定位** | Go 进程内直连 ONNX Runtime 跑 **PP-OCRv4** + **OmniParser `icon_detect.onnx`**（CPU ~30 ms）+ **AT-SPI2**，内置 `click_text`、`click_near` 与 `zoom` 自动 Set-of-Mark（`mark_id`） | 消除针对小字、开关、复制图标的反复 `zoom` 与肉眼估坐标偏点 |
| **点空安全纠偏** | 点击返回 `outcome="unchanged"` 时自动扫描周边 ±130×90 px 返回 `nearby_targets` 并缓存 `mark_id` | 消除点偏后的二次 `zoom` 恢复回合，且不盲目偏移误触邻近按钮 |
| **清晰度与 Token 平衡** | 默认 `-max-dim 1024`、`-jpeg-quality 75`、`-grid=false`、`-auto-marks=false`；`desktop_state` 返回 `active_window_bounds` 与居中 `zoom_x/zoom_y/zoom_radius` | 避免 2K 屏 12px 小字被过度压缩导致频繁 `zoom`，同时控制单图体积（~40–80 KB） |
| **动作后直接返图** | `desktop_action` / `desktop_sequence` 默认返回动作后截图，并在指令中明确禁止冗余调 `desktop_state`；支持 `include_screenshot: false` 与 `include_clipboard: true` | 避免每步操作后额外消耗一轮观察回合 |

## 3. 已落地的 P1 优化（压缩单次服务端延迟）

| 模块 | 当前实现 | 收益 |
|---|---|---|
| [capture_shm.go](https://github.com/devcxl/computer-use/blob/main/internal/x11/capture_shm.go) | **MIT-SHM 共享内存零拷贝截屏**（复用单块 SHM 段，自动 `IPC_RMID` 防泄漏，异常回退 `xproto.GetImage`） | 避免每次 2560×1440 截屏经 Unix socket 拷贝 14.7 MB |
| [waiter.go](https://github.com/devcxl/computer-use/blob/main/internal/agent/waiter.go) | **自适应双阶段帧差等待**：首等 `60ms`（慢动作 `180ms`）、`40ms` 轮询、`type`/`key`/`scroll` 1 次稳定采样上限 `600ms`、常规上限 `1200ms`，按 `max(1, w/640)` 自动降采样 | 单次动作 `wait_ms` 从早期 450–655 ms 显著下降 |
| [xtest.go](https://github.com/devcxl/computer-use/blob/main/internal/x11/xtest.go) | 改为 unchecked `FakeInput` 批发送 + 每批末事件 checked 检测 + `Sync()` | 消除多步键鼠事件的串行 X11 往返，同时保留错误检测 |
| [text.go](https://github.com/devcxl/computer-use/blob/main/internal/input/text.go) | MCP 模式默认 `-preserve-clipboard=false`，省去 2 次额外 `xsel` fork 与 `120ms` settle 等待 | 单次 `type` 节省约 **150–200 ms** |
| [server.go](https://github.com/devcxl/computer-use/blob/main/internal/mcpserver/server.go) | `CursorPos`、`ActiveWindow` 与 `CapturePrimary` 通过 goroutine 并发查询；OCR 与 OmniParser 均内置 `DiffRatio < 0.001` 帧缓存 | 并行压缩 X11 查询延迟，静态画面重复定位 `<1 ms` |

## 4. 后续可选演进方向

当前本地感知 + 执行耗时已压至百毫秒级，若要进一步缩短极复杂任务的端到端耗时，主要杠杆仍在模型侧与事件驱动：

- **XDamage 事件驱动等待**：用 X11 `XDamage` 重绘事件替代轮询帧差，进一步降低空闲轮询 CPU 占用；
- **可选本地 Grounding 小脑（`-grounding-url`）**：在具备独立显卡（如 RTX 3060）的机器上，按标准 OpenAI 兼容接口接入 2B/4B GUI Grounding 模型，对完全无锚点、无文字的复杂图形界面提供自然语言定位能力。
