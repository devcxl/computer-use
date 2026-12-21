# 语义定位与加速方案（v2 · 内嵌 ONNX PP-OCRv4 + 语义序列）

基于真实任务耗时拆解，制定在 `computer-use` Go 进程内**直接内嵌 ONNX Runtime + PP-OCRv4 中文模型**的方案（零 Python、零侧车进程），将文字定位与页面状态断言下沉到服务端，把多轮主模型往返合并进单次 `desktop_sequence` 调用。

> 实测数据来源：通过 `computer-use` MCP 完成「B 站创作中心创建并发布图文」任务，44 次工具调用，总耗时约 586 s。

## 1. 瓶颈分析与核心结论

**真正的瓶颈是主模型回合（占 98.1%），不是 MCP 服务端。**

| 指标 | 实测 |
|---|---:|
| 任务总耗时 | 586 s |
| 工具调用次数 | 44 次 |
| MCP 累计执行耗时 | 11.3 s（1.9%） |
| 模型回合间隔累计 | 574.7 s（98.1%） |
| 单轮间隔 中位数 / 平均 | 11.5 s / 13.6 s |
| `desktop_state` | **22 次**，共 0.8 s（仅回合等待就消耗 ~280 s） |
| `desktop_action` | 16 次，共 6.3 s |
| `desktop_sequence` | 5 次，共 4.2 s |

### 核心设计原则

1. **场景边界先行**：纯浏览器 Web 任务（如网页表单/后台）优先由外部 Agent 调用浏览器 DOM/CDP MCP 完成；`computer-use` + 本地 OCR 聚焦**原生桌面应用（微信、WPS、IDE、系统弹窗、文件选择框）**与跨应用操作。
2. **绝不增加“先查坐标再点击”的独立工具**：不暴露 `desktop_locate` / `desktop_ocr` 这类会导致额外回合的工具；而是把 `click_text` / `wait_for_text` 直接内置到 **`desktop_sequence` / `desktop_action`**，并在 `desktop_state` 提供 `include_ocr: true` 开关。
3. **两级路由，不绑定实验性云端小众 API**：
   - **一级（文字控件与状态断言）**：进程内直接内嵌 **ONNX Runtime + 飞桨 PP-OCRv4 ONNX 模型**（~15 MB 权重，通过 `computer-use ocr-init` 一键下载，启动 `mcp` 零配置自动加载）——离线、零 Python/OpenCV 依赖、零 API 成本、优先 CUDA 自动回退 CPU；
   - **二级（纯图标、空白区、异常恢复）**：直接回退现有 `desktop_state(zoom_x, zoom_y, grid=true)` + 主 VLM（后续若实测确有高频纯图标需求，再按标准 OpenAI 兼容接口接入本地 RTX 3060 或云端轻量 Grounding 模型，不将实验性且存在 HTTP 451 风险的 Jev 1.14 放进主路径）。

## 2. 候选定位方案对比

| 方案 | 典型耗时 | 特点与优势 | 局限与取舍 |
|---|---:|---|---|
| **进程内嵌 ONNX Runtime + PP-OCRv4**（**已落地首选**） | GPU ~30–60 ms；CPU 实测 1280×720 约 160–190 ms（缓存命中 <1 ms） | 零 Python、零独立侧车进程、`mcp` 零配置自动启用；纯 Go 前后处理 + 极薄 CGo 桥接系统 `libonnxruntime.so` | 仅适用于带文字/占位符的控件；编译依赖系统 `onnxruntime`（仍保留 `CGO_ENABLED=0` 无 OCR 编译开关） |
| **独立 Python RapidOCR 侧车** | 与内嵌接近（多一次本地 HTTP 编解码） | 无需 CGO | 用户需额外维护 Python venv 与常驻侧车进程，心智负担高（代码仍保留 `-ocr-url` 兼容接口） |
| **主 VLM + `zoom` + `grid`（兜底）** | 每轮 10–14 s | 处理图标、复杂语义、内容创作、异常恢复 | 回合贵，应仅在非文字或低置信度时介入 |
| **Jev 1.14（备选观察，暂不接入）** | 百毫秒级云端 API | 适合非文字图标/语义描述 | 图片/box 为实验功能、无“未找到”语义（需配 `noul`）、部分地区 HTTP 451、存在桌面隐私上传风险 |

## 3. 预期加速收益

以 44 轮 / 586 s 的复杂多步任务为参考：

| 指标 | 现状 | 语义序列 + RapidOCR 预期 |
|---|---:|---:|
| 工具调用回合 | 44 次（含 22 次 `desktop_state`） | **约 8–14 次** |
| 总耗时 | 586 s | **约 120–220 s**（预计降幅 60%–75%） |
| 关键杠杆 | 逐轮看图点一步 | 在 `desktop_sequence` 中打包 `[click_text, wait_for_text, click_text, type, click_text, wait_for_text]`，一次回合跑完一整段确定性流程 |

## 4. 优化后的服务端架构

```mermaid
flowchart TD
    A["主模型发起 desktop_sequence / desktop_action<br/>click_text / wait_for_text"] --> B["截取目标区域<br/>默认 ActiveWindow.Bounds / 可选全屏"]
    B --> C{"与上次 OCR 帧对比<br/>DiffRatio < 0.1%?"}
    C -- "是（窗口未变）" --> E["复用内存 OCR 缓存"]
    C -- "否（画面已变）" --> D["进程内 ONNX Runtime 推理<br/>PP-OCRv4 Det + Rec（CUDA/CPU）"]
    D --> E
    E --> F["文本归一化 + 匹配评分<br/>exact > contains + region/occurrence 消歧"]
    F --> G{"置信度达标且无歧义?"}
    G -- "是" --> H["子串字符比例插值计算中心 + offset_x/y<br/>映射回 X11 根坐标 → SafetyGate 门控"]
    H --> I["XTEST 点击 / 返回 wait_for_text 断言"]
    G -- "否（未命中或多候选歧义）" --> J["安全中止序列，返回候选列表与截图<br/>由主 VLM 用 zoom + grid 兜底"]
```

### 针对真实桌面痛点的 5 项关键设计

1. **窗口级裁剪 OCR（而非全屏 2560×1440）**
   - 默认只截取当前活动窗口区域 `ActiveWindow.Bounds` 送入 OCR（支持显式传 `scope: "screen"` 覆盖全屏，适配独立弹窗或桌面图标）。
   - 效果：像素面积缩小 50%–70%、OCR 提速 ~2×、彻底排除顶部状态栏时钟和隔壁窗口的同名文字干扰。
2. **`DiffRatio` 感知缓存（替代全屏字节哈希）**
   - 真实桌面存在光标闪烁与微小重绘，精确帧哈希几乎 0% 命中。
   - 复用现有 `Waiter.DiffRatio`（已忽略光标区与微小抖动）：仅当同区域 `DiffRatio >= 0.001` 时才重新调用 OCR 侧车，否则直接命中缓存。
3. **子串字符偏移比例插值（防长框误点）**
   - OCR 常将同一行相邻按钮合并为单个长框（如 `"保存草稿  定时发布  立即发布"`）。
   - 精确匹配取 bbox 中心；**子串匹配**按匹配子串在整行文本中的字符位置比例线性插值计算目标 X 坐标，绝不盲点整行中点。
4. **表单偏移与同名消歧**
   - `region`：`top` | `bottom` | `left` | `right` | `center`（解决页面顶部/左侧/底部多个同名 `"发布"` 冲突）；
   - `occurrence`：`0`（首个，默认）或 `-1`（最后一个，如最底部按钮）；若不指定且存在多个高分同名候选，拒绝盲点并返回候选列表；
   - `offset_x` / `offset_y`（按 `coord_scale` 单位）：解决表单左侧文字 `"标题"` 右侧点击输入框聚焦的问题。
5. **帧差驱动的 `wait_for_text`（防空烧算力）**
   - 轮询等待文字出现时，先用 `<2 ms` 的 `DiffRatio` 监听画面；**仅当首次、画面发生有效变化或每 500 ms 兜底时**才触发一次 OCR，避免高并发打满 CPU/GPU。

## 5. 接口与配置设计

### 5.1 复用现有 MCP 工具（不增加工具数量）

继续保持极简的 **4 个 MCP Tool**（`desktop_windows`、`desktop_state`、`desktop_action`、`desktop_sequence`，不新增独立 OCR 工具）：

- **`desktop_state` 新增可选参数**：
  - `include_ocr` (`bool`, 默认 `false`)：设为 `true` 时，在返回 JSON 中附带当前窗口/屏幕的结构化 OCR 文字列表（按 `coord_scale` 输出 `text`、`box`、`center`、`score`），主模型开局一次看全文字，无需额外工具。
- **`desktop_action` 与 `desktop_sequence` 新增两种语义动作类型**：

| 动作类型 | 关键字段 | 示例 | 说明 |
|---|---|---|---|
| `click_text` | `text`（必填）、`match_mode`（`exact`/`contains`，默认 `contains`）、`scope`（`window`/`screen`，默认 `window`）、`region`、`occurrence`、`offset_x`、`offset_y`、`button`（`left`/`double`/`right`） | `{"type":"click_text","text":"发布","region":"bottom","occurrence":-1}` | OCR 定位、经过 `SafetyGate` 校验并点击 |
| `wait_for_text` | `text`（必填）、`match_mode`、`scope`、`region`、`timeout_ms`（默认 `5000`，上限 `30000`） | `{"type":"wait_for_text","text":"发布成功","timeout_ms":10000}` | 帧差驱动轮询直到文字出现，超时中止序列并返回截图 |

### 5.2 极简启用方式（一步到位）

```bash
# 1. 首次下载模型（约 15 MB 到 ~/.cache/computer-use/ocr/，自动走 ModelScope / HuggingFace 镜像）
./bin/computer-use ocr-init

# 2. 可选：本地图片验证推理后端、延迟与中英文准确率
./bin/computer-use ocr-probe probe.jpg

# 3. 正常启动 MCP（无需加任何 OCR 参数，自动检测并加载内嵌引擎）
./bin/computer-use mcp
```

### 5.3 CLI 配置项

| Flag / 环境变量 | 默认值 | 说明 |
|---|---|---|
| `-ocr-model-dir` / `CU_OCR_MODEL_DIR` | `~/.cache/computer-use/ocr` | 内嵌 PP-OCRv4 模型目录（含 `det.onnx`、`rec.onnx`、`dict.txt`） |
| `-ocr-cuda` | `true` | 优先尝试 CUDA 加速，失败时静默回退 CPU |
| `-no-ocr` | `false` | 显式关闭 OCR |
| `-ocr-url` / `CU_OCR_URL` | 空（可选） | 可选兼容参数：覆盖为外部 HTTP OCR 端点 |
| `-ocr-min-score` | `0.65` | 过滤低置信度 OCR 识别框的最低阈值 |

## 6. 落地状态

1. **已完成：内嵌 ONNX Runtime + PP-OCRv4 引擎（`internal/ocr/`）**
   - 极薄 CGo 桥接系统 `libonnxruntime.so`（带 `CGO_ENABLED=0` 安全降级 stub），共享进程级 `OrtEnv`，优先 CUDA 并静默回退 CPU；
   - 默认 `DetLimitSide=1280`（2K 屏小字清晰），`click_text` 未命中时自动 `1600` 高清重试一次；`zoom/crop` 局部裁剪图走原生分辨率（小图自动 1.5× 放大），单次推理 ~60 ms；
   - 内置 `DiffRatio` 感知缓存、`computer-use ocr-init` 多镜像模型下载与 `computer-use ocr-probe` 实测工具。
2. **已完成：无文字图标按钮与小控件优化（Set-of-Mark + AT-SPI2）**
   - **Zoom 自动 Set-of-Mark（`internal/x11/marks.go`、`internal/mcpserver/marks.go`）**：`desktop_state(zoom_*/crop_*)` 自动融合 AT-SPI2 控件 + 原生分辨率 OCR + 纯 Go 视觉图标/开关检测，在放大图上绘制 `[1][2][3]` 编号，支持通过 `mark_id` 零误差点击图标和开关中心；
   - **点空安全纠偏（`nearby_targets`）**：点击返回 `outcome="unchanged"` 时自动扫描周边 ±130×90 px 控件并缓存 `mark_id`，省去二次 `zoom` 且避免盲目偏移误删；
   - **Linux AT-SPI2 无障碍树（`internal/a11y/`）**：纯 Go D-Bus 直连 `org.a11y.Bus`，支持 `desktop_state(include_ui=true)` 读取控件 `role / checked / value` 状态、`click_text` 按 `aria-label` 兜底点击无文字图标，并提供 `computer-use a11y-probe` 与 `mcp -enable-a11y` 选项；
   - **防错与剪贴板**：兼容 `click`+`text` 自动转 `click_text`；`desktop_state(include_clipboard=true)` 按需读剪贴板，并在指令中引导跨应用密钥传递优先直接 `ctrl+v`。
3. **已完成：MCP 语义动作与 `desktop_sequence` 集成（`internal/mcpserver/`）**
   - 接入 `click_text`、`wait_for_text`、`mark_id`、`nearby_targets` 与 `desktop_state(include_ocr / include_marks / include_ui / include_clipboard)`；
   - 所有解析坐标强制经过 `SafetyGate`（危险区确认/黑名单/急停熔断完全复用）；
   - 补齐 `InMemoryTransports` 端到端 `-race` 单测。
4. **已完成：内嵌 OmniParser `icon_detect` ONNX + `click_near` + 可控性增强 + MIT-SHM**
   - 抽离公共 `internal/ort/` CGo 桥（PP-OCRv4 与 OmniParser 共享唯一 `OrtEnv`），接入 11.6 MB 的 `icon_detect.onnx`（实测 CPU 推理仅 **30 ms**），`buildRegionMarks` 与 `click_near` 自动融合 AT-SPI2 + PP-OCRv4 + OmniParser；
   - 新增 **`click_near`**（锚点相对定位开关/图标/输入框，零 zoom 命中）、**`wait_for_change`**、步级 **`expect_change: true`**、**`mark_id` 16×16 局部指纹防过期校验（`stale_target`）**、**物理鼠标接管检测（`user_takeover` 柔和让权）**与高危破坏性按钮词确认；
   - X11 截屏升级为 **MIT-SHM 共享内存零拷贝**（自动 `IPC_RMID` 防泄漏，异常无感回退 `xproto.GetImage`）。

## 7. 已知边界

- **AT-SPI2 覆盖面**：GTK / Qt / Firefox 默认暴露无障碍树；Chromium / Electron 需开启 `org.a11y.Status.IsEnabled=true`（可传 `computer-use mcp -enable-a11y` 或在 Xfce 设置启用辅助技术）；对不支持 AT-SPI2 的自定义绘制窗口（如 Canvas/游戏），自动由 Zoom Set-of-Mark 视觉检测兜底；
- **零侵入降级**：未执行 `ocr-init`（或以 `CGO_ENABLED=0` 编译）时所有既有功能完全不受影响；
- **安全不降级**：OCR、AT-SPI2、`mark_id` 解析出的所有目标坐标一律换算回归一化坐标并经过现有 `SafetyGate` 检查，绝不绕过危险区域与急停熔断。
