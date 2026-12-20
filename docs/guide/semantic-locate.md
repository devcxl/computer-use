# 语义定位与加速方案（v2 · RapidOCR 侧车 + 语义序列）

基于真实任务耗时拆解，制定通过**本地轻量 OCR 侧车（RapidOCR / ONNX Runtime）** 将文字定位与页面状态断言下沉到 `computer-use` 服务端的方案，核心目标是把多轮主模型往返合并进单次 `desktop_sequence` 调用。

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
   - **一级（文字控件与状态断言）**：本地常驻 **RapidOCR（ONNX Runtime，跑飞桨 PP-OCRv4/v5 模型权重）** 侧车——离线、体积小、零 API 成本、无地区封锁；
   - **二级（纯图标、空白区、异常恢复）**：直接回退现有 `desktop_state(zoom_x, zoom_y, grid=true)` + 主 VLM（后续若实测确有高频纯图标需求，再按标准 OpenAI 兼容接口接入本地 RTX 3060 或云端轻量 Grounding 模型，不将实验性且存在 HTTP 451 风险的 Jev 1.14 放进主路径）。

## 2. 候选定位方案对比

| 方案 | 典型耗时 | 特点与优势 | 局限与取舍 |
|---|---:|---|---|
| **RapidOCR 侧车（ONNX Runtime + PP-OCRv4/v5）**（**首选**） | GPU ~30–60 ms；CPU ~100–200 ms（窗口裁剪后更快） | 一次扫描返回窗口内全部文字；仅几十 MB 依赖，零 API 费用，完全离线 | 仅适用于带文字/占位符的控件；需独立常驻侧车进程以保持 Go 主二进制零 CGO |
| **完整 PaddleOCR（PaddlePaddle 框架）** | 完整 det+rec 约 0.2–0.6 s | 官方原生生态 | 框架体积极大（数 GB）、冷启动慢，不如 RapidOCR 轻量 |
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
    C -- "否（画面已变）" --> D["调用本地 RapidOCR 侧车<br/>HTTP / Unix Socket"]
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

### 5.2 侧车 HTTP 协议（极简解耦，零 Go 侧重依赖）

Go 主程序保持 **纯 Go、零 CGO 单二进制**；OCR 通过可选本地侧车提供（默认关闭，未配置或侧车不可达时清晰报错/回退）：

- **请求**：`POST /ocr`（支持 `image/jpeg` 或 `image/png` 原始 body，或 `multipart/form-data`）
- **响应**：
```json
{
  "elapsed_ms": 42,
  "items": [
    {
      "text": "立即发布",
      "score": 0.985,
      "box": { "x": 1180, "y": 910, "width": 84, "height": 32 }
    }
  ]
}
```
- **健康检查**：`GET /health`

### 5.3 CLI 配置项

| Flag / 环境变量 | 默认值 | 说明 |
|---|---|---|
| `-ocr-url` / `CU_OCR_URL` | 空（关闭） | 本地 RapidOCR 侧车地址，如 `http://127.0.0.1:18640` |
| `-ocr-min-score` | `0.65` | 过滤低置信度 OCR 识别框的最低阈值 |

## 6. 落地里程碑

1. **阶段 1：RapidOCR 本地侧车与 PoC**
   - 在 `tools/ocr-sidecar/` 下提供极简 Python 脚本（基于 `rapidocr-onnxruntime` + 标准库 `http.server` 或 FastAPI，支持 CPU / CUDA EP 自动选择，启动即预热模型）；
   - 用本机真实截图（微信、B 站创作中心、Xfce 设置）测试延迟与准确率。
2. **阶段 2：Go 侧 OCR 客户端、缓存与匹配引擎（离线可测）**
   - 新增 `internal/ocr/`：HTTP 客户端、`DiffRatio` 感知缓存、文本规范化（全半角/空白/大小写）、精确/子串评分、字符比例插值、`region`/`occurrence`/`offset` 消歧与全面单元测试。
3. **阶段 3：MCP 语义动作与 `desktop_sequence` 集成**
   - 在 `internal/mcpserver/` 接入 `click_text`、`wait_for_text` 与 `desktop_state(include_ocr)`；
   - 坐标映射后强制经过 `SafetyGate`（危险区确认/黑名单/急停熔断完全复用）；
   - 补齐 `InMemoryTransports` 端到端 `-race` 单测。
4. **阶段 4：实机复测与文档更新**
   - 复测微信与 B 站任务，记录优化前后回合数与总耗时；
   - 仅当实测显示“无文字纯图标”仍是主要瓶颈时，再评估按标准 OpenAI 兼容接口引入独立视觉 Grounding 兜底。

## 7. 已知边界

- **无文字目标**：纯图标（放大镜、齿轮、加号）与无占位符空白输入框仍需依赖主 VLM + `zoom`/`grid` 或相对 `offset_x/offset_y` 定位；
- **侧车生命周期**：主二进制默认不强依赖 Python；未配置 `-ocr-url` 时所有既有功能完全不受影响，调用语义动作时返回清晰提示引导回退坐标点击；
- **安全不降级**：OCR 解析出的所有目标坐标一律换算回归一化坐标并经过现有 `SafetyGate` 检查，绝不绕过危险区域与急停熔断。
