# 配置指南

`computer-use` 采用 **命令行参数优先、环境变量兜底** 的极简配置方式，无需维护复杂配置文件；敏感凭据（如 `CU_API_KEY`）仅从环境变量读取，不会落盘也不会写入日志。

## 1. 环境变量一览

| 环境变量 | 必填 | 默认值 | 说明 |
|---|---|---|---|
| `CU_BASE_URL` | `run` 必填 | 无 | OpenAI 兼容 Chat Completions 基础地址（支持自动补全 `/chat/completions`，传入完整路径也可兼容） |
| `CU_API_KEY` | 视端点而定 | 空 | Bearer Token，仅放于请求头，绝不落盘或打印 |
| `CU_MODEL` | `run` 必填 | 无 | 多模态模型名称 |
| `CU_COORD_SCALE` | 否 | `normalized_1` | 模型输出的坐标体系：`normalized_1`、`grid_1000` 或 `pixel` |
| `CU_IMAGE_FORMAT` | 否 | `jpeg` | 上传给 VLM 的截图格式：`jpeg`（推荐，体积小延迟低）或 `png` |
| `CU_HOTKEY` | 否 | `super+f12` | 全局急停组合键（传空字符串可禁用热键急停，仅保留角落 Fail-safe） |
| `DISPLAY` | 否 | 系统默认 | X11 Display 地址（如 `:0`），会被同步透传给 `xsel` 及 `smoke` 启动的终端 |

## 2. 命令行参数参考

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
| `-auto-deny-high` | `false` | 设为 `true` 时，高风险区域动作直接拦截，不在终端阻塞等待人工确认 |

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

## 3. 坐标标尺 (`CU_COORD_SCALE`)

不同视觉大模型在训练时使用的坐标空间各不相同。`computer-use` 在适配器层按 `CU_COORD_SCALE` 将模型返回的坐标统一归一化为内部 `[0.0, 1.0]`，再映射到主屏物理像素：

| 取值 | 适用模型习惯 | 换算公式 |
|---|---|---|
| `normalized_1` | 要求模型直接输出 `0.0 ~ 1.0` 浮点比例 | 直接校验 `[0, 1]` |
| `grid_1000` | **推荐**。适配 Qwen2.5-VL / Qwen-VL-Max / Gemini 等擅长 `0 ~ 1000` 整数网格的模型 | `coord / 1000.0` |
| `pixel` | 适配习惯输出发送截图绝对像素坐标的模型 | `x / imgWidth`, `y / imgHeight` |

> **选型建议**：优先选用经过 GUI Grounding 微调的模型（如 **Qwen-VL-Max / Qwen2.5-VL-72B**、**Gemini 2.5 Pro / Flash** 或 **UI-TARS**），并配合 `grid_1000` 使用，点击准确率通常显著高于通用对话多模态模型。

## 4. 常见云端 / 本地端点接入示例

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

./bin/computer-use run "滚动浏览当前文档并找到安装说明"
```

### OpenRouter

```bash
export CU_BASE_URL="https://openrouter.ai/api/v1"
export CU_API_KEY="sk-or-..."
export CU_MODEL="qwen/qwen2.5-vl-72b-instruct"
export CU_COORD_SCALE="grid_1000"
```

### 本地 OpenAI 兼容推理服务（vLLM / llama.cpp server）

虽然默认面向云端，但由于协议完全一致，直接指向本地地址即可：

```bash
export CU_BASE_URL="http://127.0.0.1:8080/v1"
export CU_API_KEY=""
export CU_MODEL="Qwen2.5-VL-7B-Instruct"
export CU_COORD_SCALE="grid_1000"
```

## 5. 默认运行时参数（内置调优值）

以下参数已在代码中配置了针对 X11 桌面与云端 API 的平衡默认值：

- **截图缩放与压缩**：长边 `1280px`，JPEG Quality `85`（1080p 缩放后单图约 60~150KB，大幅降低云端上传 RTT）。
- **滑动窗口记忆**：向 VLM 传递最近 `10` 步紧凑文本轨迹 + 仅最新 1 张截图，兼顾多步记忆与 Token 成本。
- **VLM 容错**：默认尝试 `response_format: {"type": "json_object"}`，若端点返回 400/422 不支持则自动降级并缓存；429/5xx 指数退避重试最多 2 次；JSON 解析失败自动附带错误消息纠偏重试 1 次，仍失败安全降级为 `fail` 动作。
- **双阶段等待**：普通动作首等 `200ms`（双击与回车首等 `400ms`），每 `100ms` 轮询差分，连续 2 次变化像素 `< 0.1%` 判定稳定，最大等待 `2s`。
