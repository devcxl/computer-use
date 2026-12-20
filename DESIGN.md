# computer-use 设计文档

> 状态：核心已实现（Go 单二进制版，M0/M1/M3 与 M2 云端适配器代码及离线单元测试已通过，待图形会话实机跑 `probe` / `smoke` 验收）；`uinput` 后端（M5）保留接口、按需触发。
> 目标环境：Manjaro Linux + Xfce + X11（已验证 `go 1.27.5`、`xsel`、`xrandr`、`xdotool`、`ffmpeg` 可用，`/dev/uinput` 存在且带 ACL；`xvfb-run` 未安装）。

## 1. 目标与非目标

**目标**：做一个极轻量的单二进制本地桌面操作工具（Go 编译，零运行时环境依赖）：截屏与窗口状态采集 → 云端 VLM 决策 → 注入 X11 输入 → 双阶段校验结果，能稳定跑通 3~5 个真实任务（打开应用、填表单、批量点击、复制一段文字并粘贴、滚动找内容）。

**非目标**：通用全能 Agent、本地推理引擎集成、跨机器编排、后台无头模式、绕过登录或验证码、前期兼容多屏异构布局。聚焦单机、单个 X11 图形会话、单一目标显示器（默认主屏）、人工可随时急停接管。

## 2. 技术选型与极简依赖

核心原则：**尽量用 Go 标准库，零 CGO，单文件二进制交付**。

| 能力 | 选型 | 说明 |
|---|---|---|
| 语言与并发 | **Go**（`context.WithCancel` + goroutine） | 急停、超时、取消全链路统一传播 |
| X11 协议层 | **`github.com/jezek/xgb`**（纯 Go） | 单一依赖覆盖截屏（`xproto.GetImage`）、窗口查询（EWMH）、显示器信息（`randr`）、鼠键注入（`xtest`）与独立急停（`QueryKeymap` + `QueryPointer`） |
| 图像缩放与帧差 | **`golang.org/x/image/draw`** + 标准库 `image/jpeg` | 缩放用标准扩展库；双阶段帧差直接遍历 `image.RGBA` 字节切片，毫秒级完成 |
| 剪贴板 | 系统 **`xsel`**（已安装，`-b -i` / `-b -o`） | 托管 X11 Selection，规避手写 Selection 守护进程与管道阻塞 |
| 云端 VLM 客户端 | 标准库 **`net/http`** + **`encoding/json`** | 直接调用 OpenAI 兼容 Chat Completions 接口，复用 Keep-Alive 连接，无需重型 SDK |
| CLI 与审计日志 | 标准库 **`flag`** + **`log/slog`** | 命令行入口（`probe`/`smoke`/`run`/`mcp`）+ JSONL 结构化轨迹落盘 |
| MCP 服务层 | **`github.com/modelcontextprotocol/go-sdk/mcp`** | 标准 `stdio` MCP Server，向外部 Agent 暴露 `desktop_state` 与 `desktop_action` |
| 按需内核输入（M5） | 纯 Go `syscall`/`unix` ioctl 写 `/dev/uinput` | 仅在实测遇到 XTEST 被屏蔽时启用 |

## 3. 总体架构

```mermaid
flowchart TB
    subgraph Loop["Agent 循环 (共享 context.Context)"]
        P["Task / Trajectory 状态"] --> V["VisionClient (云端 HTTP)"]
        V --> A["Action 校验与坐标换算"]
        A --> G["Safety 门控"]
        G --> R["Runtime: 执行 + 双阶段校验"]
        R --> P
    end
    subgraph IO["能力层 (纯 Go X11)"]
        S["Capture: xgb 单屏截屏 + 缩放"] --> V
        S --> R
        WInfo["Window: EWMH 焦点/WM_CLASS/光标"] --> V
        WInfo --> T
        R --> B["InputBackend"]
        B --> X["XTestBackend (xgb/xtest)"]
        B -. "按需 M5" .-> U["UinputBackend"]
        R --> T["TextInjector (xsel + 终端特判)"]
        T --> B
        R --> W["Waiter: 画面稳定 + 生效判断"]
    end
    subgraph Guard["安全与急停"]
        H["双保险急停 (角落 Fail-safe / QueryKeymap)"] -. "cancel()" .-> Loop
        G1["按键/动作白名单"] --> G2["风险区与终端确认"] --> G3["JSONL 轨迹日志"]
    end
    G --> Guard
    V -. "HTTPS + JPEG" .-> M[("云端 VLM / OpenAI 兼容接口")]
```

### 目录结构（计划）

```
computer-use/
├── DESIGN.md
├── go.mod
├── go.sum
├── cmd/
│   └── computer-use/
│       └── main.go         # CLI 入口、环境变量配置、信号监听
└── internal/
    ├── x11/
    │   ├── conn.go         # 单一 xgb.Conn、EWMH Atom 缓存、键盘映射表
    │   ├── capture.go      # 目标显示器截屏（GetImage）、缩放与坐标元信息
    │   ├── overlay.go      # 可选 10x10 坐标刻度网格叠加与局部裁剪放大
    │   ├── window.go       # 活动窗口 ID/标题/WM_CLASS 与光标查询
    │   ├── xtest.go        # InputBackend 的 XTEST 实现
    │   └── hotkey.go       # QueryKeymap + QueryPointer 独立急停监听（M3）
    ├── mcpserver/
    │   ├── server.go       # stdio MCP Server（desktop_state / desktop_action / 急停熔断 / 串行锁）
    │   └── server_test.go  # 基于 InMemoryTransports 的端到端竞态单测
    ├── input/
    │   ├── backend.go      # InputBackend 接口（纯底层鼠键）
    │   ├── keys.go         # Canonical 键名规范、别名归一化与 X11 keysym 映射
    │   ├── text.go         # TextInjector（xsel 剪贴板保护 + 终端特判）
    │   └── uinput.go       # 按需扩展（M5）
    ├── action/
    │   ├── action.go       # Action 结构体、严格校验与归一化坐标换算
    │   └── action_test.go
    ├── vision/
    │   ├── client.go       # VisionClient 接口与滑动窗口轨迹组装
    │   └── openai.go       # net/http 云端 OpenAI 兼容适配器（M2 暂缓实现）
    └── runtime/
        ├── waiter.go       # 双阶段帧差校验
        ├── waiter_test.go
        ├── safety.go       # 风险门控、黑名单组合键、角落 Fail-safe、终端确认
        └── runner.go       # 主循环、防死循环状态机、JSONL 日志与截图落盘
```

## 4. 核心接口与规范

### 4.1 底层输入与文本注入解耦

`InputBackend` 只负责原子鼠键事件（接收 `ctx` 以便长操作中途可被急停取消）；文本注入由 `TextInjector` 组合 `xsel` 与 `InputBackend` 完成，避免职责重叠。

```go
type MouseButton string

const (
    ButtonLeft   MouseButton = "left"
    ButtonMiddle MouseButton = "middle"
    ButtonRight  MouseButton = "right"
)

type InputBackend interface {
    Move(ctx context.Context, x, y int) error
    MouseDown(ctx context.Context, x, y int, btn MouseButton) error
    MouseUp(ctx context.Context, x, y int, btn MouseButton) error
    Click(ctx context.Context, x, y int, btn MouseButton, count int) error
    Drag(ctx context.Context, x1, y1, x2, y2 int, btn MouseButton, duration time.Duration) error
    Scroll(ctx context.Context, x, y, dy, dx int) error
    Key(ctx context.Context, combo string) error // Canonical 组合键，如 "ctrl+shift+v"
    Close() error
}

type TextInjector interface {
    TypeText(ctx context.Context, text string, windowClass string) error
}
```

- **XTEST 键码映射说明**：X11 `XTestFakeKeyEvent` 接收的是物理 `keycode` 而非 `keysym`。`x11.Conn` 初始化时通过 `GetKeyboardMapping` 缓存 `keysym → (keycode, needShift)` 映射表，执行组合键时保证按压顺序（修饰键下 → 主键下/上 → 修饰键上），并在错误或 `ctx` 取消时用 `defer` 释放已按下的修饰键，避免卡键。

### 4.2 文本注入与剪贴板约束

- **终端窗口特判**：维护终端 `WM_CLASS` 集合（`xfce4-terminal`, `alacritty`, `kitty`, `xterm`, `gnome-terminal`, `konsole`, `wezterm` 等）。命中终端时粘贴快捷键切换为 `ctrl+shift+v`，其余 GUI 窗口使用 `ctrl+v`。
- **剪贴板异步保护（基于 `xsel`）**：
  1. 注入前通过 `xsel -b -o`（带 500ms 超时）备份原剪贴板纯文本内容；
  2. 通过 `xsel -b -i` 写入待输入文本；
  3. 发送粘贴快捷键并等待 150~200ms，确保目标程序完成 X11 Selection 异步拉取；
  4. 恢复原剪贴板内容（避免污染用户剪贴板）。
- **纯 ASCII 短文本**：单行纯 ASCII 可选直接走 `Key` 序列；含中文、特殊符号或多行文本一律走剪贴板粘贴。

### 4.3 动作模型与 Canonical 键名规范

```go
type ActionType string

const (
    ActClick       ActionType = "click"
    ActDoubleClick ActionType = "double_click"
    ActRightClick  ActionType = "right_click"
    ActDrag        ActionType = "drag"
    ActScroll      ActionType = "scroll"
    ActKey         ActionType = "key"
    ActType        ActionType = "type"
    ActWait        ActionType = "wait"
    ActDone        ActionType = "done"
    ActFail        ActionType = "fail"
)

type Action struct {
    Type       ActionType `json:"type"`
    X          *float64   `json:"x,omitempty"`           // 归一化 0~1（目标显示器内）
    Y          *float64   `json:"y,omitempty"`           // 归一化 0~1（目标显示器内）
    EndX       *float64   `json:"end_x,omitempty"`       // drag 终点 x（0~1）
    EndY       *float64   `json:"end_y,omitempty"`       // drag 终点 y（0~1）
    DX         *int       `json:"dx,omitempty"`          // scroll 水平步数（右正左负）
    DY         *int       `json:"dy,omitempty"`          // scroll 垂直步数（下正上负，prompt 显式约定）
    Text       *string    `json:"text,omitempty"`        // type 输入内容
    Key        *string    `json:"key,omitempty"`         // Canonical 组合键，如 "ctrl+c" / "enter"
    DurationMs *int       `json:"duration_ms,omitempty"` // wait 时长（默认 1000，上限 10000）
    Thought    string     `json:"thought"`               // 当前进度与计划简述（进入历史轨迹）
    Reason     string     `json:"reason"`                // 动作意图（写入审计日志）
}
```

- **Canonical 键名表**：所有内部与模型侧统一小写标准名：
  - 修饰键：`ctrl`, `shift`, `alt`, `super`
  - 功能键：`enter`, `esc`, `tab`, `backspace`, `delete`, `space`, `up`, `down`, `left`, `right`, `home`, `end`, `page_up`, `page_down`, `f1`~`f12`
  - 字符键：`a`~`z`, `0`~`9` 及常见符号名
  - 解析层内置别名归一化（如 `Return`→`enter`、`Escape`→`esc`、`Control`→`ctrl`、`Cmd`/`Meta`→`super`、`PageUp`→`page_up`）。
- **宽进严出**：解析层剥除 Markdown 代码块、提取首个平衡 `{...}` 并归一化键名别名；执行层调用 `Action.Validate()` 严格校验必填字段、坐标 `[0, 1]` 边界及合法组合键，不合格直接拒绝并把错误原因喂回下一轮轨迹。

## 5. 云端 VLM 适配层与上下文管理（M2 固化契约）

基于 Go 标准库 `net/http` 对接云端 OpenAI 兼容 Chat Completions 端点（同时也天然兼容后续可能接入的本地 OpenAI 兼容服务）。

| 配置项（环境变量 / Flag） | 说明 |
|---|---|
| `CU_BASE_URL` | 云端 API 端点，如 `https://.../v1` |
| `CU_API_KEY` | 仅从环境变量读取，不落盘、不进日志 |
| `CU_MODEL` | 优先选用具备 GUI Grounding 能力的云端模型（如 Qwen-VL-Max / Qwen2.5-VL-72B、Gemini 2.5 Pro/Flash） |
| `CU_COORD_SCALE` | 模型原生坐标标尺：`normalized_1`（`0~1`）、`grid_1000`（`0~1000`）或 `pixel`（按发送图尺寸），适配器统一换算到内部 `0~1` |
| `CU_IMAGE_FORMAT` | 默认 `jpeg`（quality 85，长边 1024~1280，体积约 60~150KB，大幅降低云端上传延迟）；可选 `png` |
| `CU_TIMEOUT` / `CU_MAX_RETRIES` | 单次请求超时（默认 30s）；对网络错误、429、5xx 做指数退避重试，上限 2 次 |
| `temperature` / `max_tokens` | 默认 `temperature=0`，限制 `max_tokens`（如 512）控制延迟与费用 |

### 滑动窗口上下文（防健忘 & 控云端费用）

每轮请求包含：
1. **System Prompt**：动作 Schema、Canonical 键名表、坐标标尺约定、严禁一次输出多个动作。
2. **任务目标**：用户任务描述 + 剩余步数预算。
3. **最近 10 步文本轨迹**：每步记录 `step_id`、`thought`、`action`、执行结果（`changed` / `unchanged` / `still_changing` / `blocked` + 原因）。
4. **当前桌面状态**：活动窗口标题、`WM_CLASS`、目标显示器逻辑分辨率。
5. **视觉输入**：默认仅附带**当前最新截图**（JPEG base64），不累积历史多图，控制云端 token 与带宽消耗。

### 容错与定位增强

- 优先传 `response_format: {"type": "json_object"}`，端点报错不支持时自动降级并缓存端点能力，走纯文本 `{...}` 提取。
- 解析失败向模型附带错误提示重试 1 次；仍失败返回 `fail` 动作，不崩溃。
- **定位增强预留**：若连续点击 `unchanged`，预留“局部裁剪放大（Crop & Zoom）”二次定位扩展点。

## 6. 循环与双阶段校验策略

1. **前置检查**：检查 `ctx.Err()`（急停/信号）、鼠标角落 Fail-safe、全局步数上限（默认 `max_steps = 30`）。
2. **状态采集**：截取目标显示器 `preFrame`（`image.RGBA`），查询光标与活动窗口信息（`windowID`, `wmClass`, `title`）。
3. **决策与门控**：调用 `VisionClient` → 规范化并 `Validate()` → 经 `Safety` 门控决定放行、拒绝或终端人工确认。
4. **动作执行**：调用 `InputBackend` 或 `TextInjector` 执行。
5. **双阶段帧差校验**（直接遍历 `image.RGBA` 字节切片，毫秒级无外部库）：
   - **阶段 A（画面稳定等待）**：
     - 初始等待（点击/输入 200ms；回车/启动应用类可配 400ms）；
     - 之后每 100ms 采样一帧，计算相邻两帧 `(frame_t, frame_{t-1})` 的变化像素占比（忽略光标周围 32x32 区域及微小色差，默认噪声阈值 `< 0.1%`）；
     - 连续 2 次低于噪声阈值判定画面已稳定；超过最大等待时间（默认 2s）仍在变化，直接结束等待并标记为 `still_changing`，**不误判为无变化**。
   - **阶段 B（动作生效判定）**：
     - 将最终 `postFrame` 与执行前 `preFrame` 对比（同噪声阈值），结合活动窗口 `windowID` / 标题是否切换，产出明确结果：
       - `changed`：画面有效变化或活动窗口切换；
       - `unchanged`：画面与窗口均无有效变化；
       - `still_changing`：超时时画面仍在动态变化，交由 VLM 下一轮结合新截图判断。
6. **防死循环状态机**：
   - 允许连续有效重复操作（如"滚动找内容"时连续 `scroll` 且每步为 `changed` 不拦截）；
   - 连续 2 步非 `wait` 动作结果为 `unchanged` → 在下一轮上下文注入明确提示，引导模型修正坐标或换策略；
   - 连续 3 步 `unchanged` 或连续 3 步完全相同动作且均未产生有效变化 → 中断并报告；
   - 全局 `max_steps` 兜底。
7. **审计落盘**：每会话新建目录，以 JSONL 记录每步窗口元信息、动作、校验结果、耗时与 token 用量，按配置保存关键帧截图供回放。

## 7. 安全护栏（M3）

不依赖模型自报 `confidence`，采用**确定性规则门控 + `context` 双保险急停**：

1. **双保险急停（目标 200ms 内生效）**：
   - **鼠标角落 Fail-safe（M1 起生效）**：动作前与 `Drag`/`Wait` 轮询中查询光标，若人工将鼠标移至主屏左上角 `(0..5, 0..5)`，立即触发 `cancel()` 并返回 `ErrEmergencyStop`。
   - **独立急停热键（M3 生效）**：弃用高频且 Agent 自身会用的 `Esc`，改用独立组合键（默认 `super+f12`，可配 `ctrl+alt+pause`）。在独立 goroutine 中以 30ms 轮询 `xproto.QueryKeymap`（免权限、无视 X11 菜单展开或全屏 Grab，支持左右修饰键），命中即触发 `cancel()`，同时中断正在进行中的云端 HTTP 请求与等待循环。
2. **风险等级与白名单门控**：
   - **黑名单组合键**：默认拒绝 `ctrl+alt+del`、`ctrl+alt+backspace`、`alt+f4`、`super+l` 等高危系统热键。
   - **坐标边界与危险区域**：严格限制在目标显示器 `[0, 1]` 内；对系统面板/任务栏、窗口关闭按钮区域设为高风险区。
   - **非抢焦点人工确认**：触发高风险动作时，在运行 Agent 的终端阻塞提示输入 `y/N`（带超时默认拒绝），**不在桌面弹 GUI 对话框**，避免抢占目标应用焦点破坏现场。

## 8. 里程碑

| 阶段 | 内容 | 验收标准 | 状态 |
|---|---|---|---|
| M0 环境 | 初始化 `go.mod` 与 `xgb`，验证单屏截屏、RandR 主屏坐标、EWMH 活动窗口 `WM_CLASS`、光标查询与 `xsel` 备份恢复 | 跑通 `computer-use probe`：保存主屏 JPEG、打印光标与活动窗口信息、验证 `xsel` 读写恢复无污染 | 已实现，待实机跑 `probe` |
| M1 输入与校验层 | 实现 `x11`（`capture`/`window`/`xtest`）、`input`（`keys`/`text` 含终端特判）、`action`、`waiter`（双阶段帧差）、角落 Fail-safe、JSONL 日志与核心单测 | `go test -race ./...` 通过；实机跑 `computer-use smoke` 自动打开终端输入中英文并校验 `changed` | 已实现（单测通过），待实机跑 `smoke` |
| M2 云端 VLM 闭环 | `vision/openai.go`（`net/http`）、滑动窗口轨迹、JSON 容错、坐标标尺换算 | 离线 `httptest` 单测通过；实机配置云端端点后"打开设置并截图"连续 5 次至少 4 次成功 | 代码已就绪，实机评测暂缓 |
| M3 安全与鲁棒性 | `QueryKeymap` 独立急停 goroutine、风险区/黑名单门控、终端确认、防死循环状态机、坏 JSON 恢复 | 菜单展开/全屏下急停 <200ms 生效且无卡键；动画页不误判无变化；坏 JSON 不崩溃 | 已实现（单测通过），待实机验证急停 |
| M4 评测与归因 | 5 个目标任务各跑 10 次，统计成功率、步数、云端耗时、token 成本与点偏根因 | 产出评测报告，量化定位瓶颈，明确是否存在 XTEST 失效场景 | 待做 |
| M5 uinput（按需） | 纯 Go ioctl 写 `/dev/uinput` 虚拟鼠键，热插拔与权限实测 | 仅当 M4 实测遇到 XTEST 被屏蔽或需迁移 Wayland 时启动；坐标误差 < 3px | 按需触发 |

## 9. 风险与对策

| 风险 | 影响 | 对策 |
|---|---|---|
| 云端 VLM 定位误差与网络延迟 | 点偏、单步耗时高 | 选用带 GUI Grounding 能力的云端模型并匹配 `coord_scale`；发压缩 JPEG 降上传延迟；预留 Crop & Zoom 重试 |
| X11 组合键卡键 / 键码不一致 | 修饰键未释放导致系统操作紊乱 | 启动时读 `GetKeyboardMapping` 建表；组合键释放放进 `defer`，急停取消也保证释放 |
| 动态画面干扰帧差 | 动画/光标闪烁触发误判或超时 | 拆分"画面稳定"与"动作生效"两阶段；设像素占比阈值并忽略光标区；超时标 `still_changing` |
| 滚动等重复动作被误杀 | 正常翻页触发死循环中断 | 仅对"相同动作且 `unchanged`"计数，配合全局 `max_steps` 兜底 |
| 中文与终端粘贴异常 | 输入法吞字或终端出现 `^V` | 非 ASCII/多行统一走 `xsel`；按 `WM_CLASS` 对终端切 `ctrl+shift+v`；粘贴后延迟恢复原剪贴板 |
| X11 Grab 导致急停失灵 | 菜单/全屏下热键无响应 | 鼠标角落 Fail-safe + `xproto.QueryKeymap` 30ms 轮询双保险，免权限穿透 Grab，弃用 `Esc` |
| 多屏坐标系错位 | 包围盒黑区导致坐标偏移 | M0~M4 限定单一目标显示器（默认主屏），通过 `xgb/randr` 获取偏移换算 |
| `Xvfb` 未安装 | 无离线 X Server 环境 | 纯逻辑模块（`action`/`keys`/`waiter`/`safety`）用 `go test` 直接离线单测；X11 集成冒烟在真实 Xfce 会话执行 |

## 10. 技术取舍记录

- **选择 Go 而非 Python**：项目本质是本地 X11 调度 + 云端 HTTP API 编排，不涉及进程内深度学习推理。Go 零 CGO 编译为单二进制文件，无 venv/依赖冲突，标准库直接搞定 HTTP/JSON/图像帧差/日志，且 `context.WithCancel` 与 goroutine 天然适合全局急停与并发取消。
- **纯 Go `xgb` 替代 `xdotool` 子进程与早期 `uinput`**：`xgb` 一套库打通 XTEST、截屏、EWMH、RandR、XInput2，延迟 <1ms 且免权限；`uinput` 保留接口但在实测需要前不引入复杂度（M5）。
- **剪贴板复用系统 `xsel`**：环境已自带 `xsel`，省去手写 X11 Selection 守护进程与死锁风险；`TextInjector` 与 `InputBackend` 解耦，换用 `uinput` 时无需重写文本逻辑。
- **云端截图默认 JPEG**：1024~1280 尺寸下 JPEG 体积仅为 PNG 的 1/5~1/10，显著降低云端 RTT 与带宽抖动。
- **用规则门控替代模型 `confidence`**：大模型自报置信度未经校准，安全边界由确定性规则（白名单、危险区、终端确认、双保险急停）兜底。
