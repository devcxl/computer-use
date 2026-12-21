# MCP 模式接入指南（外部 Agent 调用）

通过 `computer-use mcp` 子命令，你可以将本地 Linux X11 桌面控制能力以标准 **MCP（Model Context Protocol）`stdio` Server** 暴露给任意支持 MCP 的外部 Agent（如 Claude Code、Antigravity、Cursor、Claude Desktop、OpenCode 等），由外部模型（如 DeepSeek V4.1 Flash、Claude、Gemini 等）直接协同代码/终端与桌面 GUI 操作。

## 1. 启动参数一览

```bash
./bin/computer-use mcp [flags]
```

| Flag | 默认值 | 说明 |
|---|---|---|
| `-display` | `$DISPLAY` | X11 Display 地址（如 `:0`），同步透传给 `xsel` |
| `-coord-scale` | `grid_1000` | 坐标体系：`grid_1000`（`0~1000`）、`pixel`（相对缩放后截图尺寸）、`normalized_1`（`0.0~1.0`） |
| `-max-dim` | `1024` | 返回截图的长边上限（兼顾 2K 屏 12px 小字清晰度与外部 Agent 视觉 Token 开销） |
| `-image-format` | `jpeg` | `jpeg`（推荐，单图约 40–80KB）或 `png` |
| `-jpeg-quality` | `75` | JPEG 压缩质量（1–100） |
| `-image-mode` | `inline` | `inline`（MCP `ImageContent` 直接返图）或 `file`（落盘 `0600` 文件返回路径，适配不支持图像结果的客户端） |
| `-grid` | `false` | 默认在返回给模型的截图副本上叠加自适应坐标刻度网格（不影响真实桌面与帧差校验；推荐按需在单次调用传 `grid: true`） |
| `-auto-marks` | `false` | 设为 `true` 时未裁剪全屏 `desktop_state` 也默认绘制 Set-of-Mark 编号（默认仅 `zoom_*/crop_*` 自动开启，全屏按需传 `include_marks: true`） |
| `-takeover-thresh` | `60` | 序列执行/等待期间用户物理移动鼠标超过该像素阈值即柔和让权返回 `user_takeover`（设 `0` 关闭，不触发永久急停） |
| `-preserve-clipboard` | `false` | 设为 `true` 时在 `type` 输入前后备份并恢复原剪贴板（默认关闭以省去 2 次 `xsel` fork 及 120ms settle 等待，单次省约 150–200ms） |
| `-ocr-model-dir` / `CU_OCR_MODEL_DIR` | `~/.cache/computer-use/ocr` | 内嵌 ONNX 模型目录（PP-OCRv4 + OmniParser `icon_detect.onnx`）；执行一次 `computer-use ocr-init` 后，启动 `mcp` **自动启用** |
| `-ocr-cuda` | `true` | 内嵌 ONNX 优先尝试 CUDA 加速，若本机无可用 CUDA 自动静默回退 CPU |
| `-no-ocr` | `false` | 显式关闭 OCR |
| `-no-ui-det` | `false` | 显式关闭内嵌 OmniParser 图标/控件检测（回退纯 Go 视觉检测） |
| `-ocr-url` / `CU_OCR_URL` | 空（可选） | 兼容选项：显式覆盖为外部 HTTP OCR 服务地址 |
| `-ocr-min-score` | `0.60` | OCR 识别框最低置信度阈值 |
| `-no-a11y` | `false` | 关闭 Linux AT-SPI2 无障碍树查询（默认开启，可读取按钮/开关 `aria-label`、选中态与输入框值） |
| `-enable-a11y` | `false` | 启动时通过 D-Bus 开启 `org.a11y.Status.IsEnabled=true`（让 Chromium / Electron 动态暴露网页 DOM 无障碍树） |
| `-hotkey` | `super+f12` | 全局急停热键（穿透 X11 菜单/全屏 Grab） |
| `-auto-deny-high` | `false` | 设为 `true` 时彻底禁止危险区动作，即使传 `confirm_danger_zone: true` 也不放行 |
| `-log-dir` | 空（不落盘） | 传入目录路径时将每次 MCP 调用记录至 `session.jsonl`（权限 `0700`/`0600`） |

## 2. 外部 Agent 配置示例

### 通用 `mcp.json`（Antigravity / Cursor / Claude Desktop / OpenCode 等）

内置默认值已针对 1080p/2K 桌面与外部多模态 Agent 调优，通常**无需传任何额外 flag**：

```json
{
  "mcpServers": {
    "computer-use": {
      "command": "/home/devcxl/Projects/computer-use/bin/computer-use",
      "args": ["mcp"],
      "env": {
        "DISPLAY": ":0"
      }
    }
  }
}
```

### Claude Code CLI

```bash
claude mcp add computer-use \
  -e DISPLAY=:0 \
  -- /home/devcxl/Projects/computer-use/bin/computer-use mcp
```

### 一步启用内嵌中文 OCR 与图标检测（强烈推荐）

只需运行一次模型初始化（PP-OCRv4 约 15 MB + OmniParser `icon_detect.onnx` 约 11.6 MB，自动走 ModelScope / `hf-mirror` / HuggingFace），之后启动 `computer-use mcp` 会**零配置自动加载内嵌 OCR 与 UI 图标检测**（无需 Python 或额外常驻进程）：

```bash
./bin/computer-use ocr-init
./bin/computer-use ocr-probe probe.jpg                     # 可选：实测中文 OCR
./bin/computer-use ui-probe -out marked.png probe.jpg      # 可选：实测 OmniParser 图标/开关检测
./bin/computer-use a11y-probe                              # 可选：检测本机 AT-SPI2 无障碍树状态
```

### 面向高速/通用多模态模型（如 DeepSeek V4.1 Flash）的定位优先级

如果你发现模型点击小按钮或无文字图标容易偏移，推荐按以下顺序使用，无需改动代码：

1. **优先语义动作**：带文字控件用 `click_text`，标签旁的开关/输入框/复制图标用 `click_near(anchor, direction, kind)`（零 `zoom`、零坐标估算）；
2. **密排图标区用 `zoom` + `mark_id`**：调用 `desktop_state(zoom_x, zoom_y)` 会自动绘制 Set-of-Mark 编号 `[1][2][3]` 并返回精确 `marks`，下一轮直接传 `mark_id` 点击（无视网格估算误差）；
3. **空白区或特殊场景再走网格/标尺**：按需在单次调用传 `grid: true`；若模型更擅长像素坐标，可在配置里切换 `"-coord-scale", "pixel"`。

## 3. 暴露的 MCP 工具说明

为尽量节省外部 Agent 上下文窗口与模型回合数，Server 暴露 **4 个高内聚工具**（**刻意不提供解锁急停的工具**）：

### `desktop_windows`（只读）
直接通过 X11/EWMH 枚举当前运行中的 UI 应用窗口（**包含已最小化的窗口**，自动过滤桌面、面板/Dock），无需调用 shell / `xdotool`：
- 入参：`query`（可选，不区分大小写匹配标题、`WM_CLASS`、`WM_INSTANCE`）。
- 返回：`windows` 列表，每项包含 `window_id`、`title`、`wm_class`、`wm_instance`、`pid`、`minimized`、`active`、`bounds` 以及按当前 `coord_scale` 换算的 `coord_bounds`。

### `desktop_state`（只读）
获取当前主屏状态，不改变桌面：
- 入参：`include_screenshot`（默认 `true`）、`include_ocr`（默认 `false`；传 `zoom_*`/`crop_*` 时自动对**原生分辨率裁剪图**做 OCR，小字识别率大幅提升）、`include_marks`（传 `zoom_*`/`crop_*` 时**默认自动开启**，融合 AT-SPI2 + 原生 OCR + OmniParser `icon_detect.onnx`（未下载时回退纯 Go 视觉检测），在放大图上绘制 `[1][2][3]` Set-of-Mark 编号并返回精确 `marks` 坐标）、`include_ui`（默认 `false`，查询当前窗口 AT-SPI2 交互控件及其 `role / checked / value` 状态）、`include_clipboard`（默认 `false`，按需读取 X11 剪贴板文本，最多 8 KB）、`ocr_scope`（`window` / `screen`）、`grid`（可选覆盖 `-grid`）、**`zoom_x / zoom_y / zoom_radius`** 或 `crop_x / crop_y / crop_w / crop_h`。
- 返回：`halted` 状态、`coord_scale`、主屏与缩放图尺寸、`view_bounds`、光标坐标、活动窗口（ID / PID / 标题 / `WM_CLASS` + **`active_window_bounds`**）、可选 `ocr` / `marks` / `ui_elements` / `clipboard`，以及 `ImageContent`（或 `file` 模式下的 `file_path`）。

### `desktop_sequence`（推荐：批量原子动作）
一次提交 1~20 个连续动作（如 `[activate app="wechat", click_text "文件传输助手", type "你好", key "enter"]` 或 `[click_near anchor="无限配额" direction="right" kind="control", click_text "立即发布" expect_change=true, wait_for_change]`），大幅削减外部 LLM 往返回合：
- 入参：`steps`（动作数组，支持 `click`/`double_click`/`right_click`/`drag`/`scroll`/`key`/`type`/`wait`/`activate`/`click_text`/`click_near`/`wait_for_text`/`wait_for_change`；点击支持 **`mark_id`** 并带局部像素指纹防过期校验 `stale_target`；每步支持 `expect_change`、`delay_ms` 与 `confirm_danger_zone`）、`step_delay_ms`（默认 `60ms`）、`include_screenshot`（默认 `true`，仅末尾返回 1 张图）、`grid`。
- 执行特性：每步执行前均实时检查安全门控、急停熔断、Fail-safe、**物理鼠标接管（`user_takeover` 柔和让权）**与 `mark_id` 局部防过期；`click_text` / `click_near` 命中高危破坏性按钮词（如「彻底删除」「确认支付」）自动触发 `needs_confirmation`。

### `desktop_action`（单步写操作）
串行执行单个原子操作，自动经过安全门控、XTEST/剪贴板注入与自适应双阶段帧差校验：
- 入参：`type`（`click` / `double_click` / `right_click` / `drag` / `scroll` / `key` / `type` / `wait` / `activate` / **`click_text`** / **`click_near`** / **`wait_for_text`** / **`wait_for_change`**）、**`mark_id`**（来自最新 `marks` / `ui_elements` / `nearby_targets`，执行前校验局部指纹防止误点过期界面）、坐标/语义与动作参数、`include_screenshot`（默认 `true`）、`grid`、`confirm_danger_zone`。
- `click_near` 动作：无需 `zoom` 即可直接点击文字锚点旁边的无文字开关/图标/输入框，例如 `{"type":"click_near","anchor":"无限配额","direction":"right","kind":"control"}` 或 `{"type":"click_near","anchor":"sk-","direction":"right","kind":"icon"}`。
- `activate` 动作：通过 `app`（匹配 `WM_CLASS` / 实例 / 标题子串，取最匹配且未最小化的窗口）或 `window_id`（来自 `desktop_windows`）直接聚焦并恢复已有窗口。
- **点空安全纠偏（`nearby_targets`）**：若点击返回 `outcome="unchanged"`，服务端不盲目乱点邻近像素，而是快速扫描点击点周边 ±130×90 px 内的控件并返回 `nearby_targets`（含 `mark_id` 与精确中心），下一轮直接按 `mark_id` 点中，无需额外 `zoom`。
- 返回：`status`（`ok` / `blocked` / `needs_confirmation` / `loop_guard` / `not_found` / `ambiguous` / `stale_target` / `user_takeover` / `unchanged` / `halted`）、双阶段校验结果（`changed` / `unchanged` / `still_changing` / `waited` / `matched` / `timeout` / `takeover`）、可选 `ocr` / `nearby_targets`、最新窗口几何与动作后截图。

## 4. MCP 模式安全、接管与急停熔断

1. **串行防踩踏**：服务端对并发到达的 4 个 MCP 工具调用均通过 `execMu` 自动串行排队，避免鼠标与 `xsel` 剪贴板冲突。
2. **永久急停熔断（Latch）**：
   - 人工按下 `Super+F12` 或将鼠标甩至主屏左上角 `(0..5, 0..5)` → 30ms 内立即打断正在执行的动作并释放全部修饰键/鼠标键；
   - **MCP Server 进程不退出**（避免部分客户端自动重启继续乱点），而是进入永久 `halted = true` 熔断态，拒绝一切后续 `desktop_action` 与 `desktop_sequence`（返回 `isError: true`），必须由人工重启/重连 MCP 服务才能恢复。
3. **物理鼠标接管让权（`user_takeover`）**：
   - 序列步间或 `wait_for_change` / `expect_change` 等待期间，用户物理拖动鼠标超过 `-takeover-thresh`（默认 `60 px`）即柔和中止剩余步骤并返回 `status: "user_takeover"`，不锁死会话。
4. **规则门控、局部防过期与防空转**：
   - 黑名单热键（`alt+f4`、`ctrl+alt+delete`、`super+l`、急停热键等）永远 `blocked`，传 `confirm_danger_zone=true` 也无法绕过；
   - 危险区域（顶部系统面板）与高危破坏性按钮关键词（如「彻底删除」「确认支付」）默认返回 `needs_confirmation`；
   - `mark_id` 点击前校验 `window_id` 与 `16×16` 局部指纹，页面突变时拒绝误点并返回 `stale_target`；
   - 连续 2 次 `unchanged` 自动返回纠偏 `hint`，连续 4 次相同位置无效点击触发 `loop_guard` 软拦截。
