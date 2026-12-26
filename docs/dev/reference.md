# MCP 参数与工具参考

启动参数、子命令参数、MCP 工具入参与返回字段、内置运行时默认值。

## 1. MCP 启动参数一览

```bash
computer-use mcp [flags]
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

## 2. 暴露的 MCP 工具说明

为尽量节省外部 Agent 上下文窗口与模型回合数，Server 暴露 **5 个高内聚工具**（**刻意不提供解锁急停的工具**）：

### `desktop_windows`（只读）
直接通过 X11/EWMH 枚举当前运行中的 UI 应用窗口（**包含已最小化的窗口**，自动过滤桌面、面板/Dock），无需调用 shell / `xdotool`：
- 入参：`query`（可选，不区分大小写匹配标题、`WM_CLASS`、`WM_INSTANCE`）。
- 返回：`windows` 列表，每项包含 `window_id`、`title`、`wm_class`、`wm_instance`、`pid`、`minimized`、`active`、`bounds` 以及按当前 `coord_scale` 换算的 `coord_bounds`。

### `desktop_apps`（只读）
扫描 XDG 桌面入口（`~/.local/share/applications`、`/usr/share/applications`、Flatpak/Snap 导出目录）列出可启动应用，并按当前窗口匹配运行状态：
- 入参：`query`（可选，不区分大小写匹配桌面 id、应用名、`wm_class`、`exec`、分类）、`include_hidden`（默认 `false`，是否包含 `Hidden`/`NoDisplay` 条目）、`running_only`（默认 `false`，仅返回已有窗口的应用）、`limit`（默认 `50`，最大 `500`，`0` 表示不限；结果中运行中的应用优先排序）。
- 返回：`apps` 列表，每项包含 `id`（桌面文件 id，如 `baidunetdisk`）、`name`（本地化名称）、`name_default`、`exec`、`icon`、`categories`、`terminal`、`wm_class`、`running`，运行中时附带 `window_id`、`window_title`、`minimized`；`total` 为截断前总数，`count` 为本次返回数量。

### `desktop_state`（只读）
获取当前主屏状态，不改变桌面：
- 入参：`include_screenshot`（默认 `true`）、`include_ocr`（默认 `false`；传 `zoom_*`/`crop_*`/`scope=window` 时自动对**原生分辨率裁剪图**做 OCR，小字识别率大幅提升）、`include_marks`（传 `zoom_*`/`crop_*`/`scope=window` 时**默认自动开启**，融合 AT-SPI2 + 原生 OCR + OmniParser `icon_detect.onnx`（未下载时回退纯 Go 视觉检测），在放大图上绘制 `[1][2][3]` Set-of-Mark 编号并返回精确 `marks` 坐标）、`include_ui`（默认 `false`，查询当前窗口 AT-SPI2 交互控件及其 `role / checked / value` 状态）、`include_clipboard`（默认 `false`，按需读取 X11 剪贴板文本，最多 8 KB）、`ocr_scope`（`window` / `screen`）、**`scope`**（`screen` 默认 / `window`：自动裁剪到当前活动窗口，不能与 `zoom_*`/`crop_*` 同用）、**`window_only`**（`true` 等价于 `scope=window`）、**`ocr_max_items`**（默认 `40`，最大 `500`，`0` 表示不限）、`grid`（可选覆盖 `-grid`）、**`zoom_x / zoom_y / zoom_radius`** 或 `crop_x / crop_y / crop_w / crop_h`。
- 返回：`halted` 状态、`coord_scale`、主屏与缩放图尺寸、`view_bounds`、光标坐标、活动窗口（ID / PID / 标题 / `WM_CLASS` + **`active_window_bounds`**）、可选 `ocr`（含 `ocr_total` / `ocr_truncated` 指示截断）/ `marks` / `ui_elements` / `clipboard`，以及 `ImageContent`（或 `file` 模式下的 `file_path`）。同一次响应中 `marks` 与 `ui_elements` 的 `id` 共用唯一命名空间（`ui_elements` 接在 `marks` 之后），`mark_id` 可直接点击任一列表中的目标。

### `desktop_sequence`（推荐：批量原子动作）
一次提交 1~20 个连续动作（如 `[activate app="wechat", click_text "文件传输助手", type "你好", key "enter"]` 或 `[click_near anchor="无限配额" direction="right" kind="control", click_text "立即发布" expect_change=true, wait_for_change]`），大幅削减外部 LLM 往返回合：
- 入参：`steps`（动作数组，支持 `click`/`double_click`/`right_click`/`move`/`drag`/`stroke`/`scroll`/`key`/`type`/`wait`/`activate`/`launch`/`click_text`/`click_near`/`wait_for_text`/`wait_for_change`；点击支持 **`mark_id`** 并带局部像素指纹防过期校验 `stale_target`；每步支持 `expect_change`、`delay_ms` 与 `confirm_danger_zone`）、`step_delay_ms`（默认 `60ms`）、`include_screenshot`（默认 `true`，仅末尾返回 1 张图）、`grid`，以及末尾截图/OCR 选项：**`screenshot_scope`**（`screen` 默认 / `window` 自动裁剪到当前活动窗口）、**`crop_x / crop_y / crop_w / crop_h`**（显式裁剪，不能与 `screenshot_scope=window` 同用）、**`include_ocr`**（对末尾截图区域做 OCR，返回 `post_ocr`）、**`ocr_max_items`**（默认 `40`，最大 `500`，`0` 不限）。
- 执行特性：每步执行前均实时检查安全门控、急停熔断、Fail-safe、**物理鼠标接管（`user_takeover` 柔和让权）**与 `mark_id` 局部防过期；`click_text` / `click_near` 命中高危破坏性按钮词（如「彻底删除」「确认支付」）自动触发 `needs_confirmation`。

### `desktop_action`（单步写操作）
串行执行单个原子操作，自动经过安全门控、XTEST/剪贴板注入与自适应双阶段帧差校验：
- 入参：`type`（`click` / `double_click` / `right_click` / **`move`** / `drag` / **`stroke`** / `scroll` / `key` / `type` / `wait` / `activate` / **`launch`** / **`click_text`** / **`click_near`** / **`wait_for_text`** / **`wait_for_change`**）、**`mark_id`**（来自最新 `marks` / `ui_elements` / `nearby_targets`，执行前校验局部指纹防止误点过期界面）、坐标/语义与动作参数、`include_screenshot`（默认 `true`）、`grid`、`confirm_danger_zone`，以及动作后截图/OCR 选项：**`screenshot_scope`**（`screen` 默认 / `window` 自动裁剪到当前活动窗口）、**`crop_x / crop_y / crop_w / crop_h`**（显式裁剪，不能与 `screenshot_scope=window` 同用）、**`include_ocr`**（对动作后截图区域做 OCR，返回 `post_ocr`）、**`ocr_max_items`**（默认 `40`，最大 `500`，`0` 不限）。
- `launch` 动作：按 `app`（桌面 id / 应用名 / `wm_class`，可用 `desktop_apps` 查询）启动已安装的 `.desktop` 应用；可选 `args`（最多 32 个）与 `timeout_ms`（默认 `8000`，最大 `30000`）。若已有匹配窗口则直接激活复用；否则启动后轮询等待窗口出现并聚焦。仅启动 XDG 桌面入口，不接受任意 shell 命令。
- 键盘焦点守卫：`type` / `key` 可传 `window_id`，执行前校验当前活动窗口必须匹配；不匹配返回 `status: "focus_mismatch"` 且不发送任何输入。
- `type` 的 `input_mode`：`paste`（默认，剪贴板粘贴，支持中文/Unicode）或 `keys`（逐键发送真实按键事件，适合搜索即输入类输入框；仅支持 ASCII）。
- `scroll` 的 `dx`/`dy` 单位为滚轮档位：`1` 档约滚动 `100px`，小幅滚动建议 `1–3`；单次调用最多执行 `10` 档（超出自动截断），避免一次调用直接滚到页面底部。
- 自然指针行为：所有点击类动作（`click` / `double_click` / `right_click` / `mark_id` / `click_text` / `click_near`）以及 `drag` / `scroll` 起点，都会先从当前光标位置沿带轻微弧度与抖动的轨迹自然滑行到目标（按距离自适应 `90–420ms`，并短暂停留 `18ms`）再触发事件；对 Agent 透明，无需额外参数。
- 指针轨迹动作：
  - `move`：从当前光标位置平滑移动到 `x`/`y`，`duration_ms` 默认 `200`（范围 1–10000）。
  - `drag`：从 `x`/`y` 拖到 `end_x`/`end_y`，可选 `points`（途经点数组 `[{"x":...,"y":...}, ...]`）、`curve`（`linear` 默认 / `smooth` Catmull-Rom 平滑）、`button`（`left` 默认 / `middle` / `right`）、`duration_ms`（默认 `250`）。
  - `stroke`：按下鼠标按键后沿 `points` 全路径移动并在终点释放，适合画布绘制；`points` 至少 2 个（最多 256 个），也可用 `x`/`y` + `end_x`/`end_y` 简写两点路径；支持 `curve`、`button`、`duration_ms`（默认 `400`）；`draw` / `path` 为等价别名。
- `click_near` 动作：无需 `zoom` 即可直接点击文字锚点旁边的无文字开关/图标/输入框，例如 `{"type":"click_near","anchor":"无限配额","direction":"right","kind":"control"}` 或 `{"type":"click_near","anchor":"sk-","direction":"right","kind":"icon"}`。
- `activate` 动作：通过 `app`（匹配 `WM_CLASS` / 实例 / 标题子串，取最匹配且未最小化的窗口）或 `window_id`（来自 `desktop_windows`）直接聚焦并恢复已有窗口。
- **点空安全纠偏（`nearby_targets`）**：若点击返回 `outcome="unchanged"`，服务端不盲目乱点邻近像素，而是快速扫描点击点周边 ±130×90 px 内的控件并返回 `nearby_targets`（含 `mark_id` 与精确中心），下一轮直接按 `mark_id` 点中，无需额外 `zoom`。
- 返回：`status`（`ok` / `blocked` / `needs_confirmation` / `loop_guard` / `not_found` / `ambiguous` / `stale_target` / `focus_mismatch` / `user_takeover` / `halted`；`desktop_sequence` 另含 `unchanged` 与 `error`）、双阶段校验结果（`changed` / `unchanged` / `still_changing` / `waited` / `matched` / `timeout` / `takeover`）、可选 `ocr`（语义定位信息）/ `post_ocr`（动作后 OCR 列表，含 `post_ocr_scope` / `post_ocr_total` / `post_ocr_truncated`）/ `nearby_targets`、最新窗口几何与动作后截图。单步动作无可见变化时 `status` 为 `ok` 且 `outcome` 为 `unchanged`；`error` 表示序列内部执行/校验失败并保留已完成步骤的 `step_results`。

## 3. 子命令参数参考

### `computer-use ocr-init`

一次性下载内嵌 PP-OCRv4 与 OmniParser `icon_detect.onnx` 模型（自动多镜像回退）：

| Flag | 默认值 | 说明 |
|---|---|---|
| `-dir` | `$CU_OCR_MODEL_DIR` 或 `~/.cache/computer-use/ocr` | 模型保存目录 |
| `-force` | `false` | 强制重新下载覆盖已有文件 |
| `-skip-ui` | `false` | 跳过 `icon_detect.onnx`，仅下载 PP-OCRv4 OCR 模型 |

### `computer-use ocr-probe <image>`

对本地图片实测内嵌 PP-OCRv4 推理后端（CUDA/CPU）、耗时与中英文识别结果：

| Flag | 默认值 | 说明 |
|---|---|---|
| `-dir` | `$CU_OCR_MODEL_DIR` 或默认缓存目录 | 模型目录 |
| `-cuda` | `true` | 优先尝试 CUDA，失败自动静默回退 CPU |
| `-min-score` | `0.60` | 最低识别置信度阈值 |
| `-limit-side` | `1280` | 检测缩放长边上限（传 `0` 保持原生分辨率，不做缩放） |

### `computer-use ui-probe <image>`

对本地图片实测内嵌 OmniParser `icon_detect.onnx` 图标/开关/按钮检测：

| Flag | 默认值 | 说明 |
|---|---|---|
| `-dir` | `$CU_OCR_MODEL_DIR` 或默认缓存目录 | 模型目录 |
| `-cuda` | `true` | 优先尝试 CUDA，失败静默回退 CPU |
| `-conf` | `0.25` | 最低检测置信度阈值 |
| `-out` | 空 | 可选输出路径，保存绘制 `[1][2][3]` Set-of-Mark 编号的预览 PNG |

### `computer-use a11y-probe`

只读探测本机 AT-SPI2 状态并枚举当前活动窗口的可交互无障碍控件（`role / checked / value / box`）：

| Flag | 默认值 | 说明 |
|---|---|---|
| `-display` | `$DISPLAY` | 指定 X11 Display |
| `-enable` | `false` | 查询前通过 D-Bus 设置 `org.a11y.Status.IsEnabled=true` |

### `computer-use probe`

| Flag | 默认值 | 说明 |
|---|---|---|
| `-display` | `$DISPLAY` | 指定 X11 Display |
| `-out` | `probe.jpg` | 截图输出文件路径 |
| `-max-dim` | `1280` | 缩放长边上限 |
| `-format` | `jpeg` | 输出格式（`jpeg` / `png`） |
| `-skip-clipboard` | `false` | 跳过 `xsel` 剪贴板读写恢复测试 |

### `computer-use smoke`

| Flag | 默认值 | 说明 |
|---|---|---|
| `-display` | `$DISPLAY` | 指定 X11 Display |
| `-log-dir` | `./sessions/smoke-<timestamp>` | 冒烟日志目录 |
| `-hotkey` | `$CU_HOTKEY` 或 `super+f12` | 急停热键 |
| `-keep-terminal` | `false` | 测试结束后保留打开的终端窗口 |

### `computer-use run`

```bash
computer-use run [flags] "<任务描述>"
```

| Flag | 默认值 | 说明 |
|---|---|---|
| `-display` | `$DISPLAY` | 指定 X11 Display |
| `-base-url` | `$CU_BASE_URL` | 覆盖 API Base URL |
| `-model` | `$CU_MODEL` | 覆盖模型名称 |
| `-coord-scale` | `$CU_COORD_SCALE` 或 `normalized_1` | 模型坐标标尺 |
| `-image-format` | `$CU_IMAGE_FORMAT` 或 `jpeg` | 截图编码格式（`jpeg` / `png`） |
| `-max-steps` | `30` | 单次任务最大步数上限 |
| `-log-dir` | `./sessions/run-<timestamp>` | 会话审计日志与截图落盘目录 |
| `-hotkey` | `$CU_HOTKEY` 或 `super+f12` | 全局急停热键 |
| `-auto-deny-high` | `false` | 设为 `true` 时，高风险动作直接拦截，不等待人工确认 |

## 4. 默认运行时参数（内置调优值）

- **截图缩放与压缩**：
  - `mcp` 模式：长边 `1024px`、JPEG Quality `75`（`zoom` 放大图上限 `896px`，最多 3×），兼顾 2K 屏小字清晰度与视觉 Token 成本；
  - `run` 模式：长边 `1280px`、JPEG Quality `85`。
- **内嵌 ONNX 感知**：
  - PP-OCRv4：默认 `DetLimitSide=1280`（宽屏 `click_text` 未命中时自动 `1600` 重试一次；`zoom`/`crop` 走原生分辨率，`<480px` 小图自动 1.5× 放大），`MinScore=0.60`，帧差缓存阈值 `0.1%` / TTL `30s`；
  - OmniParser `icon_detect.onnx`：640×640 RGB letterbox，`ConfThresh=0.25`、`IOUThresh=0.45`，过滤面积 `>25%` 的大容器框，同样具备帧差缓存。
- **AT-SPI2 遍历预算**：单次查询超时 `250ms`、最多遍历 `500` 节点 / 深度 `20` / 返回 `120` 个可见交互控件，绝不卡死在超大网页 DOM 中。
- **自适应双阶段等待（`Waiter`）**：普通动作首等 `60ms`（`double_click`/`enter`/`drag`/`stroke`/`launch` 首等 `180ms`），每 `40ms` 轮询帧差；`type` / 普通 `key` / `scroll` / `move` 等快速动作只需 1 次稳定采样且上限 `600ms`，其余动作连续 2 次变化 `< 0.1%` 判定稳定，最大等待 `1200ms`。
- **应用发现与启动**：`desktop_apps` 每次扫描 XDG 桌面入口并按 `StartupWMClass` / 桌面 id / 应用名 / `Exec` 基名匹配当前窗口，默认最多返回 50 条且运行中应用优先；`launch` 默认 `timeout_ms=8000`，每 `120ms` 轮询窗口列表，已有窗口优先激活。
- **截图/OCR 范围**：`desktop_state` 支持 `scope=window` / `window_only=true` 自动裁剪活动窗口；`desktop_action` / `desktop_sequence` 支持 `screenshot_scope=window` 或 `crop_*`，并可 `include_ocr=true` 对同一区域做 OCR；OCR 列表默认最多 40 条（`ocr_max_items` 可调，最大 500）。
- **滑动窗口记忆（`run` 模式）**：向 VLM 传递最近 `10` 步紧凑文本轨迹 + 仅最新 1 张截图；自动降级不支持 `json_object` 的端点，429/5xx 指数退避重试最多 2 次。
