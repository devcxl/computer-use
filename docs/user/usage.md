# 日常使用与示例

这篇讲怎么把 `computer-use` 用得顺手：对 AI 说什么、怎么减少误操作、出问题时怎么办。不需要懂任何参数。

## 对 AI 说话的方式

把 AI 当成帮你操作电脑的同事，**说清楚目标、对象和完成标准**，比一步一步指挥更省事。

| 不太好的说法 | 更好的说法 |
|---|---|
| 「帮我点一下」 | 「用 computer-use 打开系统设置，查看显示分辨率」 |
| 「处理一下消息」 | 「用 computer-use 打开微信，给文件传输助手发送『你好』」 |
| 「把网页填了」 | 「用 computer-use 在当前浏览器页面填写收货地址并提交，提交前先让我确认」 |

小技巧：

- **先告诉它用哪个应用**（「打开微信」「在浏览器当前页面」），少走弯路。
- **一次一个任务**。复杂任务拆成几步，做完一步检查结果再继续。
- **要求它在提交前停下确认**：涉及发送、提交、付款、删除时，明确说「提交前先问我」。
- **不满意就接管**：直接动鼠标，工具会自动让权；或者按 `Super+F12` 急停。

## 常见任务示例

### 查看系统信息

> 用 computer-use 打开系统设置，看看当前显示分辨率，然后告诉我。

### 在微信里发消息

> 用 computer-use 打开微信，在搜索框里找到「文件传输助手」，发送消息「你好」，发送前先给我看要发的内容。

### 在浏览器里查资料

> 用 computer-use 在当前浏览器新建标签页，搜索「Manjaro 安装 onnxruntime」，把前三条结果标题读给我。

### 填写表单

> 用 computer-use 看一下当前窗口的表单，告诉我有哪些输入框，先不要填。

### 打开应用

> 用 computer-use 打开百度网盘，看看有没有登录。

AI 会先用 `desktop_apps` 查到 `baidunetdisk`，再用 `launch` 动作打开（已打开则直接切到现有窗口）；需要输入文字时可指定 `window_id` 防止焦点跑到别的窗口。

### 连续操作（一次提交多个步骤）

如果你熟悉 MCP，可以让 AI 用 `desktop_sequence` 一次提交连续动作，例如「唤起微信 → 点击文件传输助手 → 输入文字 → 回车」：

```json
{
  "steps": [
    { "type": "activate", "app": "wechat" },
    { "type": "click_text", "text": "文件传输助手" },
    { "type": "type", "text": "你好" },
    { "type": "key", "key": "enter" },
    { "type": "wait_for_change" }
  ],
  "step_delay_ms": 120
}
```

关键提交步骤可加 `expect_change: true`：如果点击没生效会立即停下，避免在错误页面继续输入。

### 拖拽、移动与画布绘制

需要拖动滑块、框选文字，或者在画板里画曲线时，可以让 AI 使用带轨迹的动作：

```json
{
  "steps": [
    { "type": "move", "x": 200, "y": 300, "duration_ms": 200 },
    { "type": "drag", "x": 200, "y": 300, "end_x": 600, "end_y": 300, "duration_ms": 400 },
    { "type": "stroke", "points": [{"x": 200, "y": 500}, {"x": 400, "y": 560}, {"x": 600, "y": 500}], "curve": "smooth", "duration_ms": 800 }
  ]
}
```

- `move` 让光标平滑滑到目标位置；
- `drag` 支持途经点 `points`、`curve: "smooth"` 与 `button`（`left` / `middle` / `right`）；
- `stroke` 会按住鼠标沿 `points` 轨迹移动并在终点松开，适合自由绘制。

## 遇到这些提示是什么意思

AI 可能会把工具返回的英文状态转述给你，常见的有：

| 状态 | 意思 | 你需要做什么 |
|---|---|---|
| `needs_confirmation` | 动作落在危险区域或点到了危险按钮 | 确认没问题后让 AI 重试并确认 |
| `user_takeover` | 你动了鼠标，工具主动让权 | 操作完让 AI 继续即可 |
| `stale_target` | 界面在你点击前变了，工具拒绝误点 | 让 AI 重新看一眼屏幕再点 |
| `focus_mismatch` | 当前焦点窗口与要求的 `window_id` 不一致，工具拒绝输入 | 让 AI 重新激活目标窗口后再试 |
| `unchanged` | 点了但界面没变化，可能点空了 | AI 会根据 `nearby_targets` 纠偏，一般无需干预 |
| `halted` | 触发了急停熔断 | 重启或重连 MCP 服务 |

## 更稳的用法

- **把急停热键记牢**：默认 `Super+F12`，也可以把鼠标甩到屏幕左上角。
- **模型识别不准时**：确认已执行 `ocr-init` 下载本地 OCR 和图标模型。
- **点击总是偏**：把 `CU_COORD_SCALE` / `-coord-scale` 设为 `grid_1000`（MCP 默认）。
- **Chrome / Electron 网页控件读不到**：启动 MCP 时加 `-enable-a11y`。
- **想看 AI 每一步做了什么**：启动 MCP 时加 `-log-dir /path/to/logs`，日志里有每步截图和 `session.jsonl`。

## 需要更多细节

- 客户端接入步骤：[接入 AI 客户端（MCP）](./mcp)
- 常用配置与环境变量：[配置与参数](./configuration)
- 安全机制说明：[安全与急停](./safety)
- 工具入参与返回字段：[MCP 参数与工具参考](../dev/reference)
