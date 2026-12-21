# 配置与参数

`computer-use` 采用 **命令行参数优先、环境变量兜底** 的极简配置方式，无需维护复杂配置文件；敏感凭据（如 `CU_API_KEY`）仅从环境变量读取，不会落盘也不会写入日志。

## 1. 常用环境变量

| 环境变量 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `DISPLAY` | 否 | 系统默认 | X11 Display 地址（如 `:0`），同步透传给 `xsel` 及 `smoke` 启动的终端 |
| `CU_COORD_SCALE` | 否 | `run`: `normalized_1`；`mcp`: `grid_1000` | 模型坐标体系：`grid_1000`、`pixel` 或 `normalized_1` |
| `CU_IMAGE_FORMAT` | 否 | `jpeg` | 截图编码格式：`jpeg`（推荐，体积小延迟低）或 `png` |
| `CU_HOTKEY` | 否 | `super+f12` | 全局急停组合键（传空字符串禁用热键急停，保留左上角 Fail-safe） |
| `CU_OCR_MODEL_DIR` | 否 | `~/.cache/computer-use/ocr` | 本地识别模型目录（也尊重 `XDG_CACHE_HOME`） |
| `CU_BASE_URL` | `run` 必填 | 无 | OpenAI 兼容 Chat Completions 基础地址（支持自动补全 `/chat/completions`） |
| `CU_API_KEY` | 视端点而定 | 空 | Bearer Token，仅放于请求头，绝不落盘或打印 |
| `CU_MODEL` | `run` 必填 | 无 | 云端多模态模型名称 |

`CU_OCR_URL` 为可选兼容项，用于显式覆盖为外部 HTTP OCR 服务地址（优先级高于内嵌 OCR）。

## 2. 坐标标尺 (`CU_COORD_SCALE`)

不同视觉大模型习惯的坐标空间不同，`computer-use` 会统一换算成内部比例再映射到屏幕物理像素：

| 取值 | 适用模型习惯 | 换算公式 |
|---|---|---|
| `grid_1000` | **推荐**（`mcp` 默认）。适配 DeepSeek V4.1 Flash、Qwen2.5-VL / Qwen-VL-Max、Gemini 等 `0 ~ 1000` 整数网格模型 | `coord / 1000.0` |
| `normalized_1` | 要求模型直接输出 `0.0 ~ 1.0` 浮点比例 | 直接校验 `[0, 1]` |
| `pixel` | 适配习惯输出发送截图绝对像素坐标的模型 | `x / imgWidth`, `y / imgHeight` |

## 3. 云端 / 本地模型端点示例（`run` 模式）

### 阿里云百炼（Qwen-VL）

```bash
export CU_BASE_URL="https://dashscope.aliyuncs.com/compatible-mode/v1"
export CU_API_KEY="sk-..."
export CU_MODEL="qwen-vl-max"
export CU_COORD_SCALE="grid_1000"

computer-use run "在当前桌面打开文件管理器"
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

## 4. 需要更多细节

- 全部子命令参数、MCP 启动参数与默认调优值：[MCP 参数与工具参考](../dev/reference)
- 客户端接入步骤：[接入 AI 客户端（MCP）](./mcp)
