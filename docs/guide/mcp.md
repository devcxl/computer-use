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
| `-max-dim` | `896` | 返回截图的长边上限（控制外部 Agent 对话 Token 与兼容 API 尺寸限制） |
| `-image-format` | `jpeg` | `jpeg`（推荐，单图约 25–60KB）或 `png` |
| `-jpeg-quality` | `68` | JPEG 压缩质量（1–100） |
| `-image-mode` | `inline` | `inline`（MCP `ImageContent` 直接返图）或 `file`（落盘 `0600` 文件返回路径，适配不支持图像结果的客户端） |
| `-grid` | `false` | 默认在返回给模型的截图副本上叠加自适应坐标刻度网格（不影响真实桌面与帧差校验；推荐按需在单次调用传 `grid: true`） |
| `-preserve-clipboard` | `false` | 设为 `true` 时在 `type` 输入前后备份并恢复原剪贴板（默认关闭以省去 2 次 `xsel` fork 及 settle 等待，单次省约 250ms） |
| `-ocr-model-dir` / `CU_OCR_MODEL_DIR` | `~/.cache/computer-use/ocr` | 内嵌 PP-OCRv4 ONNX 模型目录；执行一次 `computer-use ocr-init` 后，启动 `mcp` **自动启用**，无需额外参数或侧车进程 |
| `-ocr-cuda` | `true` | 内嵌 OCR 优先尝试 CUDA 加速，若本机无可用 CUDA 自动静默回退 CPU |
| `-no-ocr` | `false` | 显式关闭 OCR（即使本地已下载模型） |
| `-ocr-url` / `CU_OCR_URL` | 空（可选） | 兼容选项：显式覆盖为外部 HTTP OCR 服务地址 |
| `-ocr-min-score` | `0.65` | OCR 识别框最低置信度阈值 |
| `-no-a11y` | `false` | 关闭 Linux AT-SPI2 无障碍树查询（默认开启，可读取按钮/开关 `aria-label`、选中态与输入框值） |
| `-enable-a11y` | `false` | 启动时通过 D-Bus 开启 `org.a11y.Status.IsEnabled=true`（让 Chromium / Electron 动态暴露网页 DOM 无障碍树） |
| `-hotkey` | `super+f12` | 全局急停热键（穿透 X11 菜单/全屏 Grab） |
| `-auto-deny-high` | `false` | 设为 `true` 时彻底禁止危险区动作，即使传 `confirm_danger_zone: true` 也不放行 |
| `-log-dir` | 空（不落盘） | 传入目录路径时将每次 MCP 调用记录至 `session.jsonl`（权限 `0700`/`0600`） |

## 2. 外部 Agent 配置示例

### 通用 `mcp.json`（Antigravity / Cursor / Claude Desktop 等）

```json
{
  "mcpServers": {
    "computer-use": {
      "command": "/home/devcxl/Projects/computer-use/bin/computer-use",
      "args": [
        "mcp",
        "-coord-scale", "grid_1000",
        "-max-dim", "896"
      ],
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
  -- /home/devcxl/Projects/computer-use/bin/computer-use mcp -coord-scale grid_1000 -max-dim 896
```

### 一步启用内嵌中文 OCR（强烈推荐）

只需运行一次模型初始化（约 15 MB，从 ModelScope / HuggingFace 自动拉取 PP-OCRv4 权重），之后启动 `computer-use mcp` 会**零配置自动加载内嵌 OCR**（无需 Python 或额外常驻进程）：

```bash
./bin/computer-use ocr-init
./bin/computer-use ocr-probe probe.jpg   # 可选：实测识别结果与耗时
```

### 面向高速/通用多模态模型（如 DeepSeek V4.1 Flash）的调优建议

如果你发现模型点击小按钮容易偏移，推荐按以下顺序微调，无需改动任何代码：

1. **开启坐标网格叠加**：在 `args` 中追加 `"-grid"`，让截图边缘带有 `0, 100, ..., 1000` 刻度参考线；
2. **善用局部裁剪放大**：模型可在调用 `desktop_state` 时传入 `crop_x / crop_y / crop_w / crop_h` 放大密排区域（放大图会自动标注**全局坐标刻度**，看完直接点无需换算）；
3. **测试坐标标尺**：如果不确定所用模型对 `grid_1000` 还是 `pixel` 更准，只需在配置里切换 `"-coord-scale", "pixel"` 对比 2~3 次点击即可确定。

## 3. 暴露的 MCP 工具说明

为尽量节省外部 Agent 上下文窗口与模型回合数，Server 暴露 **4 个高内聚工具**（**刻意不提供解锁急停的工具**）：

### `desktop_windows`（只读）
直接通过 X11/EWMH 枚举当前运行中的 UI 应用窗口（**包含已最小化的窗口**，自动过滤桌面、面板/Dock），无需调用 shell / `xdotool`：
- 入参：`query`（可选，不区分大小写匹配标题、`WM_CLASS`、`WM_INSTANCE`）。
- 返回：`windows` 列表，每项包含 `window_id`、`title`、`wm_class`、`wm_instance`、`pid`、`minimized`、`active`、`bounds` 以及按当前 `coord_scale` 换算的 `coord_bounds`。

### `desktop_state`（只读）
获取当前主屏状态，不改变桌面：
- 入参：`include_screenshot`（默认 `true`）、`include_ocr`（默认 `false`；传 `zoom_*`/`crop_*` 时自动对**原生分辨率裁剪图**做 OCR，小字识别率大幅提升）、`include_marks`（传 `zoom_*`/`crop_*` 时**默认自动开启**，融合 AT-SPI2 + OCR + 纯 Go 视觉图标/开关检测，在放大图上绘制 `[1][2][3]` Set-of-Mark 编号并返回精确 `marks` 坐标）、`include_ui`（默认 `false`，查询当前窗口 AT-SPI2 交互控件及其 `role / checked / value` 状态）、`include_clipboard`（默认 `false`，按需读取 X11 剪贴板文本，最多 8 KB）、`ocr_scope`（`window` / `screen`）、`grid`（可选覆盖 `-grid`）、**`zoom_x / zoom_y / zoom_radius`** 或 `crop_x / crop_y / crop_w / crop_h`。
- 返回：`halted` 状态、`coord_scale`、主屏与缩放图尺寸、`view_bounds`、光标坐标、活动窗口（ID / PID / 标题 / `WM_CLASS` + **`active_window_bounds`**）、可选 `ocr` / `marks` / `ui_elements` / `clipboard`，以及 `ImageContent`（或 `file` 模式下的 `file_path`）。

### `desktop_sequence`（推荐：批量原子动作）
一次提交 1~20 个连续动作（如 `[activate app="wechat", click_text "文件传输助手", type "你好", key "enter"]` 或 `[click mark_id=2, type "标题", click_text "立即发布" (region="bottom"), wait_for_text "发布成功"]`），大幅削减外部 LLM 往返回合：
- 入参：`steps`（动作数组，支持 `click`/`double_click`/`right_click`/`drag`/`scroll`/`key`/`type`/`wait`/`activate`/`click_text`/`wait_for_text`；点击类动作支持直接传 **`mark_id`** 精准命中图标/开关中心，也兼容 `click`+`text` 自动转 `click_text`；每步支持 `delay_ms` 与 `confirm_danger_zone`）、`step_delay_ms`（默认 `60ms`）、`include_screenshot`（默认 `true`，仅末尾返回 1 张图）、`grid`。
- 执行特性：每步执行前均实时检查安全门控、急停熔断与 Fail-safe；`click_text` / `mark_id` 解析出的坐标强制经过 `SafetyGate` 校验；`click_text` 在 OCR 未命中时自动提升检测分辨率至 `1600` 重试，并进一步回退 AT-SPI2 `aria-label`（可直接点无文字图标按钮）。

### `desktop_action`（单步写操作）
串行执行单个原子操作，自动经过安全门控、XTEST/剪贴板注入与自适应双阶段帧差校验：
- 入参：`type`（`click` / `double_click` / `right_click` / `drag` / `scroll` / `key` / `type` / `wait` / `activate` / **`click_text`** / **`wait_for_text`**）、**`mark_id`**（来自最新 `marks` / `ui_elements` / `nearby_targets`）、坐标/语义与动作参数、`include_screenshot`（默认 `true`）、`grid`、`confirm_danger_zone`。
- `activate` 动作：通过 `app`（匹配 `WM_CLASS` / 实例 / 标题子串，取最匹配且未最小化的窗口）或 `window_id`（来自 `desktop_windows`）直接聚焦并恢复已有窗口，例如 `{"type":"activate","app":"wechat"}`。
- `click_text` / `wait_for_text`（运行一次 `computer-use ocr-init` 即自动启用）：详见[内嵌 OCR、Set-of-Mark 与 AT-SPI2 语义定位](./semantic-locate)。
- **点空安全纠偏（`nearby_targets`）**：若点击返回 `outcome="unchanged"`，服务端不盲目乱点邻近像素，而是快速扫描点击点周边 ±130×90 px 内的控件并返回 `nearby_targets`（含 `mark_id` 与精确中心），下一轮直接按 `mark_id` 点中，无需额外 `zoom`。
- 返回：`status`（`ok` / `blocked` / `needs_confirmation` / `loop_guard` / `not_found` / `ambiguous` / `halted`）、双阶段校验结果（`changed` / `unchanged` / `still_changing` / `waited` / `matched` / `timeout`）、可选 `ocr` / `nearby_targets`、最新窗口几何与动作后截图。

## 4. MCP 模式安全与急停熔断

1. **串行防踩踏**：服务端对并发到达的 `desktop_action` 自动加锁排队，避免鼠标与 `xsel` 剪贴板冲突。
2. **永久急停熔断（Latch）**：
   - 人工按下 `Super+F12` 或将鼠标甩至主屏左上角 `(0..5, 0..5)` → 30ms 内立即打断正在执行的动作并释放全部修饰键/鼠标键；
   - **MCP Server 进程不退出**（避免部分客户端自动重启继续乱点），而是进入永久 `halted = true` 熔断态，拒绝一切后续 `desktop_action`（返回 `isError: true`），必须由人工重启/重连 MCP 服务才能恢复。
3. **规则门控与防高速空转**：
   - 黑名单热键（`alt+f4`、`ctrl+alt+delete`、`super+l` 等）永远 `blocked`，传 `confirm_danger_zone=true` 也无法绕过；
   - 危险区域（如顶部系统面板）默认返回 `needs_confirmation`，引导 Agent 先向用户确认；
   - 连续 2 次 `unchanged` 自动返回纠偏 `hint`，连续 4 次相同位置无效点击触发 `loop_guard` 软拦截，防止高速模型空转。
