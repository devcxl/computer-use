# 配置指南

`computer-use` 采用 **命令行参数优先、环境变量兜底** 的极简配置方式，无需维护复杂配置文件；敏感凭据（如 `CU_API_KEY`）仅从环境变量读取，不会落盘也不会写入日志。

## 1. 环境变量一览

| 环境变量 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `DISPLAY` | 否 | 系统默认 | X11 Display 地址（如 `:0`），同步透传给 `xsel` 及 `smoke` 启动的终端 |
| `CU_COORD_SCALE` | 否 | `run`: `normalized_1`；`mcp`: `grid_1000` | 模型坐标体系：`grid_1000`、`pixel` 或 `normalized_1` |
| `CU_IMAGE_FORMAT` | 否 | `jpeg` | 截图编码格式：`jpeg`（推荐，体积小延迟低）或 `png` |
| `CU_HOTKEY` | 否 | `super+f12` | 全局急停组合键（传空字符串禁用热键急停，保留左上角 Fail-safe） |
| `CU_OCR_MODEL_DIR` | 否 | `~/.cache/computer-use/ocr` | 内嵌 ONNX 模型目录（存放 `det.onnx` / `rec.onnx` / `dict.txt` / `icon_detect.onnx`，也尊重 `XDG_CACHE_HOME`） |
| `CU_OCR_URL` | 否 | 空 | 可选兼容项：显式覆盖为外部 HTTP OCR 端点（优先级高于内嵌 OCR） |
| `CU_BASE_URL` | `run` 必填 | 无 | OpenAI 兼容 Chat Completions 基础地址（支持自动补全 `/chat/completions`） |
| `CU_API_KEY` | 视端点而定 | 空 | Bearer Token，仅放于请求头，绝不落盘或打印 |
| `CU_MODEL` | `run` 必填 | 无 | 云端多模态模型名称 |

## 2. 命令行子命令与参数参考

### `computer-use mcp`（推荐主模式）

默认参数已针对 1080p/2K 桌面与外部多模态 Agent 调优，通常直接执行 `computer-use mcp` 即可，完整参数表见 [MCP 模式接入指南](./mcp#1-启动参数一览)：

- 推荐内置默认值：`-coord-scale grid_1000`、`-max-dim 1024`、`-jpeg-quality 75`、`-takeover-thresh 60`、`-ocr-min-score 0.60`、`-ocr-cuda=true`、`-hotkey super+f12`，并自动加载已初始化的内嵌 OCR、OmniParser 图标检测与 AT-SPI2。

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
| `-limit-side` | `1280` | 检测缩放长边上限（传 `0` 保持原生分辨率） |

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

## 3. 坐标标尺 (`CU_COORD_SCALE`)

不同视觉大模型训练时的坐标空间各不相同，`computer-use` 会统一归一化为内部 `[0.0, 1.0]` 再映射到主屏物理像素：

| 取值 | 适用模型习惯 | 换算公式 |
|---|---|---|
| `grid_1000` | **推荐**（`mcp` 默认）。适配 DeepSeek V4.1 Flash、Qwen2.5-VL / Qwen-VL-Max、Gemini 等 `0 ~ 1000` 整数网格模型 | `coord / 1000.0` |
| `normalized_1` | 要求模型直接输出 `0.0 ~ 1.0` 浮点比例 | 直接校验 `[0, 1]` |
| `pixel` | 适配习惯输出发送截图绝对像素坐标的模型 | `x / imgWidth`, `y / imgHeight` |

## 4. 常见云端 / 本地端点接入示例（`run` 模式）

### 阿里云百炼（Qwen-VL）

```bash
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-..."
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"

./bin/computer-use run "在当前桌面打开文件管理器"
```

### Google Gemini（OpenAI 兼容端点）

```bash
export CU_BASE_URL="https://generativelanguage.googleapis.com/v1beta/openai"
export CU_API_KEY="AIza..."
export CU_MODEL="gemini-2.5-flash"
export CU_COORD_SCALE="grid_1000"
```

### 本地 OpenAI 兼容推理服务（vLLM / llama.cpp server）

```bash
export CU_BASE_URL="http://127.0.0.1:8080/v1"
export CU_API_KEY=""
export CU_MODEL="Qwen2.5-VL-7B-Instruct"
export CU_COORD_SCALE="grid_1000"
```

## 5. 默认运行时参数（内置调优值）

- **截图缩放与压缩**：
  - `mcp` 模式：长边 `1024px`、JPEG Quality `75`（`zoom` 放大图上限 `896px`，最多 3×），兼顾 2K 屏小字清晰度与视觉 Token 成本；
  - `run` 模式：长边 `1280px`、JPEG Quality `85`。
- **内嵌 ONNX 感知**：
  - PP-OCRv4：默认 `DetLimitSide=1280`（宽屏 `click_text` 未命中时自动 `1600` 重试一次；`zoom`/`crop` 走原生分辨率，`<480px` 小图自动 1.5× 放大），`MinScore=0.60`，帧差缓存阈值 `0.1%` / TTL `30s`；
  - OmniParser `icon_detect.onnx`：640×640 RGB letterbox，`ConfThresh=0.25`、`IOUThresh=0.45`，过滤面积 `>25%` 的大容器框，同样具备帧差缓存。
- **AT-SPI2 遍历预算**：单次查询超时 `250ms`、最多遍历 `500` 节点 / 深度 `20` / 返回 `120` 个可见交互控件，绝不卡死在超大网页 DOM 中。
- **自适应双阶段等待（`Waiter`）**：普通动作首等 `60ms`（`double_click`/`enter`/`drag` 首等 `180ms`），每 `40ms` 轮询帧差；`type` / 普通 `key` / `scroll` 等快速动作只需 1 次稳定采样且上限 `600ms`，其余动作连续 2 次变化 `< 0.1%` 判定稳定，最大等待 `1200ms`。
- **滑动窗口记忆（`run` 模式）**：向 VLM 传递最近 `10` 步紧凑文本轨迹 + 仅最新 1 张截图；自动降级不支持 `json_object` 的端点，429/5xx 指数退避重试最多 2 次。
