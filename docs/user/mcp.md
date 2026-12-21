# 接入 AI 客户端（MCP）

通过 `computer-use mcp` 子命令，你可以把本地 Linux X11 桌面控制能力交给支持 **MCP（Model Context Protocol）** 的 AI 客户端（Claude Code、Cursor、Claude Desktop、OpenCode、Antigravity 等），由 AI 直接操作桌面。

## 1. 配置客户端

默认值已针对 1080p/2K 桌面调好，通常**不需要加任何参数**：

```json
{
  "mcpServers": {
    "computer-use": {
      "command": "/usr/bin/computer-use",
      "args": ["mcp"],
      "env": {
        "DISPLAY": ":0"
      }
    }
  }
}
```

Claude Code 也可以用命令添加：

```bash
claude mcp add computer-use \
  -e DISPLAY=:0 \
  -- computer-use mcp
```

## 2. 初始化本地识别模型（推荐）

只需运行一次（PP-OCRv4 约 15 MB + OmniParser 图标模型约 11.6 MB，自动走 ModelScope / hf-mirror / HuggingFace），之后启动 `computer-use mcp` 会自动加载，无需 Python 或额外常驻进程：

```bash
computer-use ocr-init
```

可选自检：

```bash
computer-use ocr-probe probe.jpg                 # 实测中文 OCR
computer-use ui-probe -out marked.png probe.jpg  # 实测图标/开关检测
computer-use a11y-probe                          # 检测本机无障碍树状态
```

## 3. 让 AI 用得更准

如果发现 AI 点小按钮或无文字图标容易偏，可以让它按下面的顺序操作（不需要改代码）：

1. **优先按文字/标签定位**：有文字的控件用 `click_text`，标签旁的开关/输入框/图标用 `click_near`；
2. **图标密集时先放大再点**：让 AI 用 `desktop_state` 的 `zoom_*` 局部放大，返回带编号的 `marks`，再按编号点击；
3. **实在需要坐标再开网格**：单次调用传 `grid: true`，或把坐标标尺改成模型习惯的 `pixel`。

## 4. 安全与急停

- 按 `Super+F12` 或把鼠标甩到屏幕左上角立刻停止；MCP 模式下急停后会锁定到重启/重连服务为止。
- 你动鼠标时工具会柔和让权（`user_takeover`），不会锁死会话。
- 删除、支付等危险按钮和顶部面板区域默认需要确认。

完整说明见 [安全与急停](./safety)。

## 5. 需要更多细节

- 全部启动参数、工具入参与返回字段：[MCP 参数与工具参考](../dev/reference)
- 换模型、改坐标标尺等常用配置：[配置与参数](./configuration)
- 日常怎么对 AI 提要求：[日常使用与示例](./usage)
