# 架构与实现原理

`computer-use` 采用高度解耦的 Go 单二进制架构：底层通过纯 Go `xgb` 直连 Linux X11（MIT-SHM 截屏 + XTEST 注入 + EWMH 窗口管理），感知层通过极薄 CGo 桥直连系统 `libonnxruntime.so`（同时保留 `CGO_ENABLED=0` 静态构建兼容）与纯 Go `godbus` 直连 Linux AT-SPI2，外部 Agent 通过官方 MCP Go SDK 以 `stdio` 协议接入。

## 1. 总体架构与数据流

```mermaid
flowchart TD
    Agent["外部 Agent (Claude Code / Cursor / OpenCode / Antigravity)<br/>或独立 run 模式的云端 OpenAI 兼容 VLM"] -->|MCP stdio / Runner| Core["mcpserver (4 工具 + 串行锁) / runtime.Runner"]

    subgraph Perception["本地低延迟感知层 (< 200ms)"]
        SHM["X11 MIT-SHM 截屏 + EWMH 窗口/PID/光标"]
        OCR["内嵌 ONNX PP-OCRv4 (Det 1280/1600 + Rec + CTC)"]
        UIDet["内嵌 ONNX OmniParser icon_detect (YOLOv8, ~30ms)"]
        A11y["Linux AT-SPI2 无障碍树 (godbus, aria-label/checked/value)"]
        SoM["Set-of-Mark 融合标注 + 16x16 局部防过期指纹"]
    end

    subgraph Control["安全护栏与执行层"]
        Gate["SafetyGate (黑名单热键 / 危险区 / 破坏性词 / 解析后实际标签 / Fail-safe)"]
        Takeover["物理鼠标接管检测 (user_takeover) & 30ms 急停协程"]
        Exec["XTestBackend (unchecked 批 + checked 末事件) | XselClipboard (终端特判)"]
        Wait["Waiter 自适应双阶段帧差 + nearby_targets 纠偏"]
    end

    Core --> Perception
    Perception --> Gate
    Gate --> Exec
    Exec --> Wait
    Wait --> Core
    Takeover -.-> Core
```

## 2. 目录与模块划分

```text
computer-use/
├── cmd/computer-use/               # CLI 入口，按子命令拆分文件（main.go + cmd_*.go）
├── internal/
│   ├── x11/
│   │   ├── conn.go                 # 单一 xgb.Conn、RandR 主屏检测、EWMH Atom 与键码表
│   │   ├── capture.go              # 主屏截屏入口、BiLinear 缩放与 JPEG/PNG 编码
│   │   ├── capture_shm.go          # MIT-SHM 共享内存零拷贝截屏（自动 IPC_RMID + GetImage 回退）
│   │   ├── window.go               # _NET_ACTIVE_WINDOW / _NET_CLIENT_LIST / PID / Bounds / ActivateWindow
│   │   ├── overlay.go              # CropNormalized、ZoomToMinMaxDim、自适应坐标网格与 Set-of-Mark 编号绘制
│   │   ├── xtest.go                # InputBackend 的 XTEST 实现（unchecked 批发送 + checked 末事件 + defer 防卡键）
│   │   └── hotkey.go               # QueryKeymap + QueryPointer 30ms 双保险急停监控
│   ├── input/
│   │   ├── backend.go              # InputBackend / Clipboard / TextInjector 接口解耦
│   │   ├── path.go                 # 指针轨迹重采样与 Catmull-Rom 平滑
│   │   ├── keytext.go              # ASCII 逐键输入（type input_mode=keys）
│   │   ├── keys.go                 # Canonical 键名规范、别名归一化与 keysym 映射
│   │   └── text.go                 # xsel 剪贴板注入（可选保护）+ 终端 Ctrl+Shift+V 特判
│   ├── apps/
│   │   └── apps.go                 # XDG .desktop 扫描解析、Exec 解析与应用启动
│   ├── action/
│   │   └── action.go               # Action 模型（含 click_text / click_near / move / drag / stroke / launch / wait_for_text / wait_for_change）、坐标换算与签名
│   ├── ort/
│   │   ├── ort_cgo.go              # 极薄 CGo 桥接系统 libonnxruntime.so（共享唯一 OrtEnv、CUDA 静默回退 CPU）
│   │   └── ort_nocgo.go            # CGO_ENABLED=0 编译安全降级 stub
│   ├── locate/
│   │   └── locate.go               # 纯文本匹配（Query/Candidate/Match/规范化/region/occurrence），无 OCR/X11 依赖
│   ├── imageutil/
│   │   └── imageutil.go            # 帧差比值、整数裁剪等图像/像素小工具，供 OCR/UIDet/MCP 共用
│   ├── ocr/
│   │   ├── ppocr.go                # 纯 Go PP-OCRv4 前后处理（DBNet BFS+Unclip / Rec 按宽批处理 / CTC / 帧差缓存）
│   │   ├── client.go               # Recognizer 接口 + 可选外部 HTTP OCR 兼容客户端（类型别名指向 locate）
│   │   └── download.go             # 多镜像原子化模型下载器（PP-OCRv4 + OmniParser icon_detect.onnx）
│   ├── uidet/
│   │   ├── detector.go             # 内嵌 OmniParser YOLOv8 ONNX 检测器（640x640 letterbox + NMS + 帧差缓存）
│   │   └── fallback.go             # 纯 Go 视觉控件/图标检测器（未下载 icon_detect.onnx 时的零依赖兜底）
│   ├── a11y/
│   │   └── atspi.go                # 纯 Go godbus AT-SPI2 客户端（按 PID 过滤活动窗口、预算遍历、角色/状态/值提取）
│   ├── safety/
│   │   └── safety.go               # 规则门控（黑名单热键 / 危险区 / 破坏性语义关键词）与终端确认
│   ├── agent/
│   │   ├── step_exec.go            # StepExecutor.ExecuteStep：run 与 MCP 共用的单步执行/校验入口
│   │   ├── verify.go               # VerifyAfterAction：执行后 Waiter 封装
│   │   ├── waiter.go               # 自适应双阶段帧差检测算法（按宽自动降采样）
│   │   └── runner.go               # run/smoke 主循环、防死循环状态机与 JSONL 落盘
│   ├── ctxutil/
│   │   └── sleep.go                # 可取消 Sleep，供 agent/input/x11 共用
│   ├── mcpserver/
│   │   ├── server.go               # Server 组装、5 工具注册、窗口/截图/审计辅助
│   │   ├── types.go                # MCP 输入输出结构（ActionParams 内嵌共享字段）
│   │   ├── status.go               # 状态/结果常量、loopGuard、targetStore
│   │   ├── step.go                 # 单步执行器 runStep（安全门/定位/焦点守卫/执行/等待/熔断），供 action 与 sequence 共用
│   │   ├── apps.go                 # desktop_apps：应用列表与运行窗口匹配
│   │   ├── launch.go               # launch 动作：解析 .desktop、复用已有窗口、等待新窗口
│   │   ├── screenshot.go           # 窗口级/显式裁剪截图、动作后 OCR 与 OCR 条目限流
│   │   ├── state.go                # desktop_state 处理
│   │   ├── action.go               # desktop_action 处理（调用 runStep）
│   │   ├── sequence.go             # desktop_sequence 处理（循环调用 runStep）
│   │   ├── ocr.go                  # 窗口/裁剪原生分辨率 OCR、1600 高清重试、AT-SPI2 兜底与 wait_for_text
│   │   ├── marks.go                # AT-SPI2 + OCR + OmniParser 融合标注、16x16 局部防过期与 nearby_targets
│   │   └── near.go                 # click_near 定向条带定位、wait_for_change 与物理鼠标接管检测
│   ├── vision/
│   │   ├── client.go               # VisionClient 接口、滑动轨迹与 ScriptedClient
│   │   └── openai.go               # net/http 云端 OpenAI 兼容适配器（供 run 模式）
└── docs/                           # VitePress 文档站点
```

## 3. 核心工程设计亮点

### 共享 ONNX Runtime 桥与零依赖回退

- `internal/ort` 用 ~200 行 CGo 直接封装系统 `onnxruntime_c_api.h`，PP-OCRv4（`det.onnx` + `rec.onnx`）与 OmniParser（`icon_detect.onnx`）共享进程内唯一 `OrtEnv`，避免第三方绑定版本错配；
- 若用户环境不需要内嵌 AI 模型或需极简静态二进制，`CGO_ENABLED=0` 仍可完整编译通过，视觉定位自动降级至纯 Go 视觉控件检测 + AT-SPI2。

### 多源感知融合（AT-SPI2 + PP-OCRv4 + OmniParser）

- **有文字按钮**：`click_text` 优先走窗口裁剪 PP-OCRv4（`DetLimitSide=1280`，宽屏未命中自动 `1600` 重试），支持字符比例插值避免长框误点；若无可见文字则自动回退 AT-SPI2 `aria-label`。
- **无文字开关/图标**：
  - 紧贴文字标签的控件直接用 **`click_near(anchor, direction, kind)`** 一次命中；
  - 复杂密排界面调用 `desktop_state(zoom)`（或全屏 `include_marks=true`）获得融合三源的 **`[1][2][3]` Set-of-Mark 编号**，通过 **`mark_id`** 零误差点击，且点击前自动过 `16×16` 局部指纹防过期校验；同一次 `desktop_state` 的 `marks` 与 `ui_elements` 共用唯一 ID 命名空间。
- **解析后标签复核**：`click_text` 命中文本、`click_near` 选中控件标签与 `mark_id` 缓存标签在真正执行前还会再过一次破坏性关键词门控（标签与关键词统一经 `locate.NormalizeText` 归一化），避免查询词安全但实际目标危险。

### MIT-SHM 零拷贝截屏与并行 X11 查询

- `internal/x11/capture_shm.go` 复用单块 SysV 共享内存段配合 `xgb/shm.GetImage` 避开大帧 socket 拷贝，并在 attach 后立即标记 `IPC_RMID` 保证进程异常退出不泄漏共享内存；抓屏按根 visual 的 RGB mask / 字节序转换（支持 16/24/32bpp 与 30-bit），任何环境异常自动回退 `xproto.GetImage`。
- `desktop_state` 与 `desktop_sequence` 通过 goroutine 并发执行 `CursorPos`、`ActiveWindow` 与 `CapturePrimary`。

### 底层输入与文本注入解耦

- `InputBackend` 仅负责原子鼠键事件（使用 unchecked `FakeInput` 批发送 + 每批末事件 checked 检测 + `Sync()`，单次点击延迟大幅降低），不包含剪贴板或文本逻辑；`MoveTo` 与 `DragPath` 通过 `input.ResamplePath` 沿折线/平滑曲线按时间采样，按 `duration_ms` 匀速发送 `MotionNotify`，拖拽/绘制期间 `defer` 保证释放按键。
- `Click` / `MouseDown` / `MouseUp` / `DragPath` / `Scroll` 在触发前统一通过 `moveToForPointerActionLocked` 从当前光标位置平滑移动到目标：`input.NaturalPath` 生成带轻微弧度与确定性抖动的曲线，`input.AdaptiveMoveDuration` 按距离自适应 `90–420ms`，落点后短暂停留 `18ms` 再发事件，对 Agent 完全透明。
- `type` 默认通过剪贴板粘贴支持中文；`input_mode=keys` 调用 `input.TypeTextKeys` 把 ASCII 字符映射为逐键组合发送，适配忽略粘贴的搜索型输入框。`type`/`key` 可带 `window_id`，`runStep` 在执行前校验活动窗口，不匹配返回 `focus_mismatch`。
- `internal/apps` 扫描 XDG `.desktop` 入口并解析 `Exec`；`desktop_apps` 只读列出应用及运行状态（默认 limit 50、运行中优先），`launch` 动作按 id/名称/wm_class 解析后优先激活已有窗口，否则启动并轮询等待窗口出现。
- `desktop_state` 支持 `scope=window` / `window_only=true` 自动裁剪活动窗口；`desktop_action` / `desktop_sequence` 支持 `screenshot_scope=window` 或显式 `crop_*`，并可对同一区域 `include_ocr=true` 返回 `post_ocr`；OCR 条目默认限流 40 条（`ocr_max_items` 可调）。
- `TextInjector` 组合 `xsel -b` 与 `InputBackend.Key`：按活动窗口 `WM_CLASS` 自动对终端发送 `ctrl+shift+v`，其余 GUI 发送 `ctrl+v`；MCP 模式默认关闭剪贴板备份恢复（`-preserve-clipboard=false`），省去 2 次 `xsel` fork 及 `120ms` settle 等待（约 150–200ms）。

### 自适应双阶段帧差校验（`Waiter`）

- **阶段 A（画面稳定等待）**：普通动作首等 `60ms`（`double_click`/`enter`/`drag`/`stroke` 为 `180ms`），每 `40ms` 对比相邻帧 `DiffRatio`（屏蔽光标周围 32×32 区域，按 `max(1, w/640)` 自动降采样）。`type`/普通 `key`/`scroll`/`move` 只需 1 次稳定采样且上限 `600ms`；其余动作连续 2 次变化 `< 0.1%` 判定稳定，上限 `1200ms`（超限标记 `still_changing`）。
- **阶段 B（动作生效判定）**：稳定后对比 `postFrame` 与 `preFrame` 及窗口切换输出 `changed` / `unchanged`；若 `unchanged` 且为点击动作，自动触发 `nearby_targets` 局部扫描帮助模型一击纠偏。

### Canonical 键名规范

`internal/input/keys.go` 将模型可能输出的 `Return`/`Enter`、`Escape`/`Esc`、`Cmd`/`Meta`/`Super`、`Shift+Ctrl+V`、`ctrl++` 等统一归一化为小写标准名并按固定修饰键顺序（`ctrl` → `shift` → `alt` → `super`）排序，确保键码映射与安全黑名单拦截一致可靠。

## 4. 扩展边界

- **单主屏约束**：通过 `xgb/randr` 定位主屏偏移与尺寸，规避多屏异构黑区坐标错位；
- **键位映射边界**：当前键码表覆盖 X11 keymap 第 0/1 列（常见 US/Xfce 布局），不支持 AltGr 第 3 层组合；切换键盘布局后需重连进程；
- **可插拔输入后端**：`InputBackend` 完全解耦，未来如需支持屏蔽 XTEST 的应用或迁移 Wayland，仅需新增后端实现即可；
- 早期设计背景与里程碑可参阅仓库根目录的 [DESIGN.md](https://github.com/devcxl/computer-use/blob/main/DESIGN.md)。
