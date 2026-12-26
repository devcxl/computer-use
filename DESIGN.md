# computer-use 设计文档

> 当前实现环境：Manjaro Linux + Xfce + X11（Go 版本见 `go.mod`），同时提供 **stdio MCP Server（推荐主模式）** 与 **独立云端 VLM `run` 模式**；默认构建启用进程内嵌 ONNX Runtime（PP-OCRv4 + OmniParser `icon_detect.onnx`），同时保留 `CGO_ENABLED=0` 零 CGO 静态构建兼容。

## 1. 目标与边界

**目标**：构建一个轻量、可控、低延迟的 Linux X11 单机桌面自动化工具：
- **MCP 模式（主模式）**：向外部 Agent（Claude Code、Cursor、OpenCode、Antigravity 等）暴露极简 **5 个高内聚工具**，把高频感知与手眼定位（MIT-SHM 截屏、PP-OCRv4 中文识别、OmniParser 图标/开关检测、AT-SPI2 无障碍树、Set-of-Mark `mark_id`、`click_near`）以及 XDG 应用发现/启动下沉到本地 Go 进程内完成，把外部模型回合数压到最低。
- **独立 `run` 模式**：通过标准 OpenAI 兼容 HTTP API 直接驱动云端或本地 VLM 完成桌面任务闭环。
- **安全与人机共驾**：30ms 双保险硬件/X11 级硬急停（MCP 模式永久熔断不退出）、物理鼠标接管柔和让权（`user_takeover`）、`mark_id` 局部像素指纹防过期（`stale_target`）、确定性规则门控（黑名单热键 / 危险区 / 破坏性按钮关键词）。

**边界**：聚焦单机、单个 X11 图形会话、主显示器（RandR 识别）；不涉及 Wayland、跨机器编排、无头后台运行或绕过验证码。

## 2. 技术选型与依赖

| 能力 | 实际选型 | 说明 |
|---|---|---|
| 语言与并发 | **Go**（`context.WithCancelCause` + goroutine） | 急停、超时、取消全链路统一传播，X11 查询并发执行 |
| X11 协议层 | **`github.com/jezek/xgb`** + **`golang.org/x/sys/unix`** | MIT-SHM 零拷贝截屏（自动 `IPC_RMID` + `GetImage` 回退）、EWMH 窗口枚举/PID/唤起、`randr` 主屏检测、`xtest` 批注入、`QueryKeymap` + `QueryPointer` 30ms 急停 |
| 图像与标注 | **`golang.org/x/image/draw`** + 标准库 `image/jpeg`/`png` | 双线性缩放、局部裁剪放大、自适应坐标刻度网格、Set-of-Mark 彩色编号绘制与纯 Go 视觉控件兜底检测 |
| 内嵌 AI 推理 | 极薄 CGo 桥直连系统 **`libonnxruntime.so`**（`internal/ort/`） | 共享唯一 `OrtEnv`，进程内直接跑 **PP-OCRv4**（Det + Rec + CTC）与 **OmniParser `icon_detect.onnx`**（YOLOv8）；优先 CUDA 静默回退 CPU；支持 `CGO_ENABLED=0` 安全降级 |
| 无障碍树 | **`github.com/godbus/dbus/v5`**（纯 Go） | 直连 Linux AT-SPI2（`org.a11y.Bus`），按活动窗口 `_NET_WM_PID` 过滤，预算遍历提取 `role / aria-label / checked / value` |
| 剪贴板与文本输入 | 系统 **`xsel`** + `XTestBackend` | 支持中文与多行粘贴、终端 `ctrl+shift+v` 特判、MCP 可选只读剪贴板（`include_clipboard`） |
| MCP 协议层 | **`github.com/modelcontextprotocol/go-sdk/mcp`** | 标准 `stdio` MCP Server，仅暴露 `desktop_windows` / `desktop_apps` / `desktop_state` / `desktop_action` / `desktop_sequence` |
| 云端 VLM 适配器 | 标准库 **`net/http`** + **`encoding/json`** | 供 `run` 模式调用 OpenAI 兼容 Chat Completions 接口，支持 Keep-Alive 与 429/5xx 重试 |

## 3. 总体架构

```mermaid
flowchart TB
    Client["外部 MCP Agent / run 模式云端 VLM"] --> Server["mcpserver (5 工具 + 串行锁) / runtime.Runner"]

    subgraph Perception["本地感知与定位层 (Go 进程内)"]
        Cap["X11 MIT-SHM 截屏 + EWMH 窗口/PID/光标"]
        OCR["PP-OCRv4 ONNX (Det 1280/1600 + Rec + CTC)"]
        UIDet["OmniParser icon_detect ONNX (YOLOv8, ~30ms)"]
        A11y["AT-SPI2 无障碍树 (godbus)"]
        SoM["Set-of-Mark 融合 + 16x16 局部防过期 + click_near"]
    end

    subgraph Control["安全门控与执行层"]
        Gate["SafetyGate (黑名单热键 / 危险区 / 破坏性词 / Fail-safe)"]
        Watch["30ms 急停协程 (QueryKeymap) + 物理鼠标接管检测"]
        Exec["XTestBackend (unchecked 批 + checked 末事件) | XselClipboard"]
        Wait["Waiter 自适应双阶段帧差 + nearby_targets"]
    end

    Server --> Perception
    Perception --> Gate
    Gate --> Exec
    Exec --> Wait
    Wait --> Server
    Watch -. "cancel / latch / user_takeover" .-> Server
```

### 实际目录结构

```text
computer-use/
├── cmd/computer-use/main.go        # CLI（probe / smoke / run / mcp / ocr-init / ocr-probe / ui-probe / a11y-probe）
├── internal/
│   ├── x11/
│   │   ├── conn.go                 # xgb.Conn、RandR 主屏检测、EWMH Atom 与键码表
│   │   ├── capture.go              # 主屏截屏入口、缩放与 JPEG/PNG 编码
│   │   ├── capture_shm.go          # MIT-SHM 零拷贝截屏（自动 IPC_RMID + GetImage 回退）
│   │   ├── window.go               # ActiveWindow (含 PID/Bounds)、ListWindows、ActivateWindow
│   │   ├── overlay.go              # CropNormalized、ZoomToMinMaxDim、坐标网格、Set-of-Mark 绘制
│   │   ├── xtest.go                # InputBackend XTEST 实现（unchecked 批发送 + checked 末事件 + 轨迹采样 + defer 防卡键）
│   │   └── hotkey.go               # QueryKeymap + QueryPointer 30ms 急停监控
│   ├── input/
│   │   ├── backend.go              # InputBackend / Clipboard / TextInjector 接口
│   │   ├── path.go                 # 指针轨迹重采样与 Catmull-Rom 平滑
│   │   ├── keytext.go              # ASCII 逐键输入（input_mode=keys）
│   │   ├── keys.go                 # Canonical 键名规范与 keysym 映射
│   │   └── text.go                 # XselClipboard + 终端 Ctrl+Shift+V 特判
│   ├── apps/
│   │   └── apps.go                 # XDG .desktop 扫描/解析、Exec 解析与应用启动
│   ├── action/
│   │   └── action.go               # Action 校验（含 click_text / click_near / move / drag / stroke / launch / wait_for_text / wait_for_change）与坐标归一化
│   ├── ort/
│   │   ├── ort_cgo.go              # 共享 ONNX Runtime CGo 桥（唯一 OrtEnv，CUDA 自动回退 CPU）
│   │   └── ort_nocgo.go            # CGO_ENABLED=0 降级 stub
│   ├── locate/
│   │   └── locate.go               # 纯文本匹配（Query/Candidate/Match/规范化/region/occurrence）
│   ├── imageutil/
│   │   └── imageutil.go            # 帧差比值、缩略图与像素小工具
│   ├── ctxutil/
│   │   └── sleep.go                # 可取消 Sleep
│   ├── ocr/
│   │   ├── ppocr.go                # PP-OCRv4 前后处理、CTC 解码与帧差缓存
│   │   ├── client.go               # Recognizer 接口与可选 HTTP OCR 兼容客户端
│   │   └── download.go             # 多镜像原子化模型下载器（PP-OCRv4 + OmniParser）
│   ├── uidet/
│   │   └── detector.go             # OmniParser YOLOv8 ONNX 检测器（640x640 letterbox + NMS + 缓存）
│   ├── a11y/
│   │   └── atspi.go                # 纯 Go godbus AT-SPI2 无障碍树客户端
│   ├── safety/
│   │   └── safety.go               # 黑名单热键、危险区、破坏性语义关键词确认与 Fail-safe
│   ├── agent/
│   │   ├── step_exec.go            # run 与 MCP 共用的单步执行/校验入口
│   │   ├── verify.go               # 执行后 Waiter 封装
│   │   ├── waiter.go               # 自适应双阶段帧差校验
│   │   └── runner.go               # run / smoke 主循环、防死循环与 JSONL 审计
│   ├── mcpserver/
│   │   ├── server.go               # 5 工具、串行锁、永久急停熔断、防错宽容、序列断言与审计日志
│   │   ├── apps.go                 # desktop_apps：应用列表、运行窗口匹配、limit/运行优先
│   │   ├── launch.go               # launch 动作：解析 .desktop、复用已有窗口、等待新窗口
│   │   ├── screenshot.go           # 窗口级/显式裁剪截图、动作后 OCR 与 OCR 条目限流
│   │   ├── step.go                 # 单步执行器 runStep，供 action / sequence 共用；键盘焦点校验
│   │   ├── ocr.go                  # 窗口/裁剪原生 OCR、1600 重试、AT-SPI2 兜底与 wait_for_text
│   │   ├── marks.go                # 多源 Set-of-Mark 融合、16x16 局部防过期与 nearby_targets
│   │   └── near.go                 # click_near 锚点相对定位、wait_for_change 与物理鼠标接管检测
│   ├── vision/
│   │   ├── client.go               # VisionClient 接口、滑动轨迹与 ScriptedClient
│   │   └── openai.go               # OpenAI 兼容 HTTP 适配器（供 run 模式）
└── docs/                           # VitePress 文档站点
```

## 4. 核心设计决策

### 4.1 底层输入与文本注入解耦

- `InputBackend` 仅负责原子鼠键事件（`Move`/`MoveTo`/`MouseDown`/`MouseUp`/`Click`/`Drag`/`DragPath`/`Scroll`/`Key`），`XTestBackend` 使用 unchecked `FakeInput` 批发送并在每批末事件使用 checked 请求检测 X11 错误，所有按下的修饰键/鼠标键由 `defer` 逆序释放防卡键；`MoveTo`/`DragPath` 支持按 `duration_ms` 沿折线或 Catmull-Rom 平滑曲线匀速采样，`stroke` 动作用于画布自由绘制。`Click`/`MouseDown`/`MouseUp`/`DragPath`/`Scroll` 触发前默认从当前光标位置沿 `NaturalPath`（轻微弧度 + 抖动）自适应滑行 `90–420ms` 到目标并停留 `18ms`，Agent 无需显式 `move`。
- `TextInjector` 组合 `xsel -b` 与 `InputBackend.Key`，根据活动窗口 `WM_CLASS` 对终端自动切 `ctrl+shift+v`；MCP 模式默认 `-preserve-clipboard=false` 省去 2 次 `xsel` 备份/恢复与 `120ms` settle 等待；`type` 的 `input_mode=keys` 使用 `input.TypeTextKeys` 逐键发送，适配忽略粘贴的搜索型输入框（仅 ASCII）。
- 截图/OCR 支持窗口范围：`desktop_state` 的 `scope=window`/`window_only=true` 自动裁剪活动窗口，`desktop_action`/`desktop_sequence` 支持 `screenshot_scope=window` 或 `crop_*` 与 `include_ocr`；OCR 列表默认限流 40 条（`ocr_max_items`）。
- 键盘动作 `type`/`key` 可传 `window_id` 作为焦点守卫：执行前校验活动窗口，不匹配返回 `focus_mismatch` 且不发送输入；`launch` 动作只解析并启动 XDG `.desktop` 条目，已有窗口时优先激活复用。

### 4.2 坐标标尺与多源语义定位

- 内部统一使用主屏归一化坐标 `[0.0, 1.0]`，对外支持 `grid_1000`（MCP 默认）、`pixel`、`normalized_1`。
- 优先使用语义动作压缩回合：
  - `click_text`：窗口裁剪 PP-OCRv4（`DetLimitSide=1280`，宽屏未命中自动 `1600` 重试）+ 字符比例 X 插值 + AT-SPI2 `aria-label` 兜底；
  - `click_near`：按文字锚点沿 `right`/`left`/`below`/`above` 条带融合 AT-SPI2 与 OmniParser ONNX 直击开关/图标/输入框；
  - `mark_id`：`zoom_*/crop_*` 默认生成融合三源的 Set-of-Mark 编号，点击前校验 `window_id` 与 `16×16` 局部像素指纹防止过期误点（`stale_target`）。

### 4.3 自适应双阶段帧差校验（`Waiter`）

- **阶段 A（画面稳定等待）**：普通动作首等 `60ms`（`double_click`/`enter`/`drag`/`stroke` 首等 `180ms`），每 `40ms` 采样对比相邻两帧 `DiffRatio`（屏蔽光标周围 32×32 区域，按 `max(1, w/640)` 自动降采样）。`type`/普通 `key`/`scroll`/`move` 只需 1 次稳定采样且上限 `600ms`；其余动作连续 2 次 `< 0.1%` 判定稳定，上限 `1200ms`（超时标记 `still_changing`）。
- **阶段 B（动作生效判定）**：稳定后对比 `postFrame` 与 `preFrame` 及窗口变化输出 `changed` / `unchanged`；点击 `unchanged` 时自动扫描周边控件返回 `nearby_targets`（带 `mark_id`）实现安全纠偏。

### 4.4 安全与人机共驾

- **硬急停（<30ms）**：独立协程 30ms 轮询 `QueryKeymap`（默认 `Super+F12`，穿透菜单/全屏 Grab）+ 主屏左上角 `(0..5, 0..5)` Fail-safe；MCP 模式触发后永久熔断（`halted=true`）且进程不退出，需人工重连恢复。
- **柔和物理接管**：序列执行与等待期间若用户物理拖动鼠标超过 `60 px`（`-takeover-thresh`），立即中止剩余步骤返回 `user_takeover` 而不锁死会话。
- **确定性门控**：黑名单组合键（含急停热键本身）永久 `blocked`；顶部系统面板危险区与破坏性语义按钮词（如「彻底删除」「确认支付」）默认 `needs_confirmation`（`-auto-deny-high` 可彻底禁止）；所有语义与 `mark_id` 坐标解析后一律再过 `SafetyGate`。
- **隐私权限**：审计目录 `0700`，日志与截图 `0600`，`desktop_state` 默认不读剪贴板，`CU_API_KEY` 绝不落盘。

## 5. 按需扩展接口

- `InputBackend` 与业务完全解耦，未来若遇到屏蔽 XTEST 的特殊应用或迁移 Wayland，可按需新增 `uinput` 等后端实现而无需改动上层。
- 若未来对极复杂纯图标需要开放式自然语言定位，可在现有本地 ONNX 层之上按标准 OpenAI 兼容接口接入可选本地 2B/4B Grounding 模型。
