# 语义定位、图标检测与 AT-SPI2

`computer-use` 在 Go 进程内直接内嵌 **ONNX Runtime（PP-OCRv4 中文识别 + OmniParser `icon_detect` 图标/开关检测）** 并原生接入 **Linux AT-SPI2 无障碍树**（零 Python、零独立侧车进程），将文字定位、图标/开关定位、表单状态读取与页面断言全部下沉到服务端，把外部 Agent 的多轮往返合并进单次 `desktop_sequence`。

## 1. 为什么把定位下沉到本地进程内

多轮真实桌面任务实测显示：**93%–98% 的总耗时都在等待外部 VLM 回合，而非 MCP 服务端执行**。当模型只能对着整屏压缩图肉眼估坐标、点偏后再反复 `zoom` 时，单次任务很容易膨胀到 40+ 回合。

将感知与定位下沉到本地 Go 进程内的 3 条核心原则：

1. **绝不新增“先查坐标再点击”的独立工具**：保持极简 **5 个 MCP Tool**（`desktop_windows` / `desktop_apps` / `desktop_state` / `desktop_action` / `desktop_sequence`），将 `click_text`、`click_near`、`wait_for_text`、`wait_for_change` 与 `mark_id` 直接内置进动作与序列；`desktop_apps` 仅负责应用发现，启动动作同样内置为 `launch`。
2. **三源互补，覆盖文字控件 + 无文字图标/开关**：
   - **PP-OCRv4 ONNX（~15 MB）**：窗口裁剪或 `zoom` 原生分辨率中英文识别，CPU ~60–190 ms（缓存命中 `<1 ms`）；
   - **OmniParser `icon_detect.onnx`（11.6 MB）**：专用 UI 图标/按钮/开关 YOLOv8 检测器，实测 CPU 单帧仅 **`30 ms`**（未下载时自动降级至纯 Go 视觉控件检测）；
   - **Linux AT-SPI2 无障碍树（纯 Go `godbus`）**：按活动窗口 PID 过滤，~5–20 ms 读取控件 `role`、`aria-label`、开关 `checked` 状态与输入框 `value`。
3. **场景边界清晰**：纯浏览器 Web 任务若环境支持浏览器 CDP/DOM 工具可优先走 DOM；`computer-use` 的三源本地定位面向原生桌面应用（微信、WPS、IDE、系统弹窗等）与无 CDP 场景下的浏览器页面。

## 2. 服务端定位管线

```mermaid
flowchart TD
    A["desktop_sequence / desktop_action<br/>click_text / click_near / mark_id / wait_for_text"] --> B["MIT-SHM 抓取最新画面<br/>默认 ActiveWindow.Bounds / zoom 裁剪区"]
    B --> C{"动作类型?"}
    C -- "mark_id" --> M["校验 window_id + 16x16 局部指纹<br/>变化 >22% 返回 stale_target"]
    C -- "click_text" --> O["PP-OCRv4 (1280 → 宽屏未命中 1600 重试)<br/>未命中自动回退 AT-SPI2 aria-label"]
    C -- "click_near" --> N["定位文字锚点 → 划出方向条带<br/>融合 AT-SPI2 + OmniParser 选第 index 个控件"]
    M --> G["换算 X11 根坐标 → SafetyGate 门控<br/>(危险区 / 实际命中标签的破坏性关键词 / 急停)"]
    O --> G
    N --> G
    G --> I["XTEST 点击 + Waiter 帧差校验<br/>若 unchanged 自动返回 nearby_targets (含 mark_id)"]
```

## 3. 关键工程机制

1. **窗口裁剪 + `zoom` 原生分辨率 OCR**
   - 常规 `click_text` / `desktop_state(include_ocr=true)` 默认仅截取活动窗口区域（`DetLimitSide=1280`，宽屏未命中自动 `1600` 重试），排除顶部状态栏和隔壁窗口同名干扰；
   - 传入 `zoom_*/crop_*` 时直接对**原生分辨率裁剪图**做 OCR（`<480px` 小图自动 1.5× 放大），2K 屏 12–13px 小字表单单次仅 ~61 ms 且逐字精准。
2. **字符偏移比例插值（防长框误点）**
   - 当 OCR 将同行多个按钮合并为一条文本（如 `"保存草稿  定时发布  立即发布"`）时，子串匹配按匹配片段在整行文本中的字符位置比例线性插值计算目标 X 坐标，不盲点整行中点。
3. **`click_near` 锚点相对定位（专治开关与复制图标）**
   - 表单开关（如「无限配额」右侧开关）、表格复制图标（如 `sk-****` 右侧图标）、无占位输入框（标签右侧/下方）可直接通过 `click_near(anchor, direction, kind, index)` 一击命中，无需 `zoom`。
4. **融合 Set-of-Mark（`marks` + `mark_id`）与局部防过期**
   - `desktop_state` 在 `zoom_*/crop_*` 时默认自动融合 **AT-SPI2 + 原生 OCR + OmniParser ONNX**，在图上绘制不遮挡小图标的彩色 `[1][2][3]` 编号并返回 `marks`（全屏图默认 `include_marks=false`，按需传 `true` 或启动加 `-auto-marks`）；同时返回的 `ui_elements` 与 `marks` 共用唯一 ID 命名空间，`mark_id` 可点击任一列表中的目标；
   - 每个 `mark_id` 附带 `window_id` 与目标中心 `16×16` RGB 指纹，点击前 `<1 ms` 校验防弹窗/滚动误点（`stale_target`），且不被状态栏时钟误触发。
5. **点空安全纠偏（`nearby_targets`）**
   - 绝不在点击 `unchanged` 后盲目偏移乱点（防止工具栏误触「删除」），而是快速扫描点击点周边 ±130×90 px 控件并缓存为 `mark_id`，下一轮直接精准点击，省去二次 `zoom`。
6. **帧差驱动等待与缓存**
   - PP-OCRv4 与 OmniParser 均内置 `DiffRatio < 0.001`（TTL 30s）帧缓存，缓存比较使用最长边 640px 的独立缩略图副本（不持有调用方帧引用，避免大屏抽样漏检与别名误命中）；
   - `wait_for_text` 先以 `<2 ms` 帧差监听变化，仅在首次、画面变化或每 500 ms 兜底时触发 OCR；OCR 未启用或未命中时可回退 AT-SPI2 标签，等待期间同样支持物理鼠标接管让权。

## 4. MCP 语义接口速查

### `desktop_state` 感知开关

| 参数 | 默认值 | 说明 |
|---|---|---|
| `include_ocr` | `false` | 返回结构化文字与坐标（`zoom_*/crop_*` 时自动对原生裁剪图 OCR，`ocr_scope="crop"`） |
| `include_marks` | `zoom`/`crop` 时 `true`，全屏 `false` | 融合三源检测并绘制 `[1][2][3]` Set-of-Mark 编号，缓存 `mark_id` |
| `include_ui` | `false` | 读取活动窗口 AT-SPI2 控件及 `role / checked / value` 状态 |
| `include_clipboard` | `false` | 按需读取当前 X11 剪贴板文本（最多 8 KB） |

### `desktop_action` / `desktop_sequence` 语义动作

| 动作 | 关键字段 | 示例 | 说明 |
|---|---|---|---|
| `click_text` | `text`、`match_mode`（`contains`/`exact`）、`scope`、`region`、`occurrence`、`offset_x/y`、`button` | `{"type":"click_text","text":"立即发布","region":"bottom","occurrence":-1}` | OCR（含 1600 重试）+ AT-SPI2 `aria-label` 兜底点击；`click` 只传 `text` 时亦自动兼容 |
| `click_near` | `anchor`、`direction`（`right`/`left`/`below`/`above`）、`kind`（`any`/`icon`/`control`/`a11y`/`input`）、`index`、`button` | `{"type":"click_near","anchor":"无限配额","direction":"right","kind":"control"}` | 定位文字锚点旁边的无文字开关/图标/输入框 |
| `click` + `mark_id` | `mark_id`（替代 `x/y`） | `{"type":"click","mark_id":2}` | 按最新 `marks` / `ui_elements` / `nearby_targets` 编号点击，带 `stale_target` 防过期校验 |
| `wait_for_text` | `text`、`match_mode`、`scope`、`region`、`timeout_ms`（默认 5000，上限 30000） | `{"type":"wait_for_text","text":"发布成功","timeout_ms":10000}` | 帧差驱动轮询直到目标文字出现 |
| `wait_for_change` | `timeout_ms`（默认 5000，上限 30000） | `{"type":"wait_for_change","timeout_ms":5000}` | 等待画面或活动窗口发生变化并短暂稳定，支持物理鼠标接管让权 |

## 5. 一键初始化与本地验证

```bash
# 1. 下载全部内嵌模型（PP-OCRv4 ~15 MB + OmniParser icon_detect.onnx 11.6 MB）
./bin/computer-use ocr-init

# 2. 本地验证 OCR、图标检测与 AT-SPI2
./bin/computer-use ocr-probe probe.jpg
./bin/computer-use ui-probe -out marked.png probe.jpg
./bin/computer-use a11y-probe

# 3. 零参数启动 MCP（自动加载所有已下载模型与 AT-SPI2）
./bin/computer-use mcp
```

### 相关 CLI 参数

| Flag / 环境变量 | 默认值 | 说明 |
|---|---|---|
| `-ocr-model-dir` / `CU_OCR_MODEL_DIR` | `~/.cache/computer-use/ocr` | 内嵌 ONNX 模型目录（`det.onnx`、`rec.onnx`、`dict.txt`、`icon_detect.onnx`） |
| `-ocr-cuda` | `true` | 优先尝试 CUDA 加速，失败自动静默回退 CPU |
| `-ocr-min-score` | `0.60` | OCR 识别框最低置信度阈值 |
| `-auto-marks` | `false` | 设为 `true` 时全屏 `desktop_state` 也默认绘制 Set-of-Mark 编号 |
| `-no-ocr` / `-no-ui-det` / `-no-a11y` | `false` | 按需单独关闭对应感知模块 |
| `-enable-a11y` | `false` | 启动时开启 `org.a11y.Status.IsEnabled=true`（让 Chromium/Electron 暴露网页 DOM 无障碍树） |
| `-ocr-url` / `CU_OCR_URL` | 空（可选） | 可选兼容参数：覆盖为外部 HTTP OCR 端点 |

## 6. 已知边界

- **AT-SPI2 覆盖面**：GTK / Qt / Firefox 默认暴露无障碍树；Chromium / Electron 需开启 `org.a11y.Status.IsEnabled=true`（可传 `-enable-a11y` 或在 Xfce 设置开启「辅助技术」）；自定义绘制/Canvas 界面由 OmniParser + PP-OCRv4 自动覆盖。
- **零侵入降级**：未执行 `ocr-init`（或以 `CGO_ENABLED=0` 编译）时，原有坐标点击、纯 Go 视觉 `marks` 与 AT-SPI2 均不受影响。
- **安全不降级**：所有 OCR、OmniParser、AT-SPI2、`click_near` 与 `mark_id` 解析出的最终坐标及**实际命中标签**均强制经过 `SafetyGate`（危险区 / 破坏性关键词 / 急停熔断）。
