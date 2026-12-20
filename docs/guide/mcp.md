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
| `-max-dim` | `1024` | 返回截图的长边上限（控制外部 Agent 对话 Token 与兼容 API 尺寸限制） |
| `-image-format` | `jpeg` | `jpeg`（推荐，单图约 40–80KB）或 `png` |
| `-jpeg-quality` | `80` | JPEG 压缩质量（1–100） |
| `-image-mode` | `inline` | `inline`（MCP `ImageContent` 直接返图）或 `file`（落盘 `0600` 文件返回路径，适配不支持图像结果的客户端） |
| `-grid` | `false` | 默认在返回给模型的截图副本上叠加 10×10 坐标刻度网格（不影响真实桌面与帧差校验；也可在单次 Tool 调用时按需传 `grid: true`） |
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
        "-max-dim", "1024"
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
  -- /home/devcxl/Projects/computer-use/bin/computer-use mcp -coord-scale grid_1000 -max-dim 1024
```

### 面向高速/通用多模态模型（如 DeepSeek V4.1 Flash）的调优建议

如果你发现模型点击小按钮容易偏移，推荐按以下顺序微调，无需改动任何代码：

1. **开启坐标网格叠加**：在 `args` 中追加 `"-grid"`，让截图边缘带有 `0, 100, ..., 1000` 刻度参考线；
2. **善用局部裁剪放大**：模型可在调用 `desktop_state` 时传入 `crop_x / crop_y / crop_w / crop_h` 放大密排区域（放大图会自动标注**全局坐标刻度**，看完直接点无需换算）；
3. **测试坐标标尺**：如果不确定所用模型对 `grid_1000` 还是 `pixel` 更准，只需在配置里切换 `"-coord-scale", "pixel"` 对比 2~3 次点击即可确定。

## 3. 暴露的 MCP 工具说明

为尽量节省外部 Agent 上下文窗口，Server 仅暴露 **2 个高内聚工具**（**刻意不提供解锁急停的工具**）：

### `desktop_state`（只读）
获取当前主屏状态，不改变桌面：
- 入参：`include_screenshot`（默认 `true`）、`grid`（可选覆盖 `-grid`）、`crop_x / crop_y / crop_w / crop_h`（可选局部放大）。
- 返回：`halted` 状态、`coord_scale`、主屏与缩放图尺寸、光标坐标、活动窗口（ID / 标题 / `WM_CLASS`），以及 `ImageContent`（或 `file` 模式下的 `file_path`）。

### `desktop_action`（写操作）
串行执行单个原子操作，自动经过安全门控、XTEST/剪贴板注入与双阶段帧差校验：
- 入参：`type`（`click` / `double_click` / `right_click` / `drag` / `scroll` / `key` / `type` / `wait`）、坐标与动作参数、`include_screenshot`（默认 `true`，连续批操作可设 `false` 省 Token）、`grid`、`confirm_danger_zone`（仅在人类明确同意后用于高风险区）。
- 返回：`status`（`ok` / `blocked` / `needs_confirmation` / `loop_guard` / `halted`）、双阶段校验结果（`changed` / `unchanged` / `still_changing` / `waited`）、最新窗口与动作后截图。

## 4. MCP 模式安全与急停熔断

1. **串行防踩踏**：服务端对并发到达的 `desktop_action` 自动加锁排队，避免鼠标与 `xsel` 剪贴板冲突。
2. **永久急停熔断（Latch）**：
   - 人工按下 `Super+F12` 或将鼠标甩至主屏左上角 `(0..5, 0..5)` → 30ms 内立即打断正在执行的动作并释放全部修饰键/鼠标键；
   - **MCP Server 进程不退出**（避免部分客户端自动重启继续乱点），而是进入永久 `halted = true` 熔断态，拒绝一切后续 `desktop_action`（返回 `isError: true`），必须由人工重启/重连 MCP 服务才能恢复。
3. **规则门控与防高速空转**：
   - 黑名单热键（`alt+f4`、`ctrl+alt+delete`、`super+l` 等）永远 `blocked`，传 `confirm_danger_zone=true` 也无法绕过；
   - 危险区域（如顶部系统面板）默认返回 `needs_confirmation`，引导 Agent 先向用户确认；
   - 连续 2 次 `unchanged` 自动返回纠偏 `hint`，连续 4 次相同位置无效点击触发 `loop_guard` 软拦截，防止高速模型空转。
