---
layout: home

hero:
  name: "computer-use"
  text: "让 AI 帮你操作 Linux 桌面"
  tagline: "说一句话，AI 帮你打开应用、点击按钮、输入文字。基于 Go 单二进制，支持接入 Claude Code / OpenCode / Cursor 等 AI 客户端，也可独立接云端大模型。"
  actions:
    - theme: brand
      text: 三步上手
      link: /user/getting-started
    - theme: alt
      text: 使用示例
      link: /user/usage
    - theme: alt
      text: 接入 AI 客户端
      link: /user/mcp

features:
  - title: 看得懂屏幕上的中文和按钮
    details: 内置中文文字识别、图标/开关检测与 Linux 无障碍树，AI 可以直接"点文字"和"点按钮"，不用盲猜坐标，操作更稳。
  - title: 说句话就能用，无需写脚本
    details: 在 AI 客户端里接上 MCP 服务，像使唤助手一样说出目标即可；也可以在命令行用 run 模式直接让云端大模型执行任务。
  - title: 随时能喊停，危险操作先确认
    details: 按 Super+F12 或把鼠标甩到屏幕左上角立刻停止；你动鼠标会自动接管；删除、支付等危险按钮默认先确认。
  - title: 快、轻、本地优先
    details: 单个 Go 二进制，无 Python、无常驻侧车进程；截屏与文字/图标识别都在本机完成，只有截图会发送给你选择的模型。
---

## 文档

| 文档 | 内容 |
|---|---|
| [快速开始](/user/getting-started) | 安装、三步上手、怎么喊停、常见问题 |
| [使用示例](/user/usage) | 怎么对 AI 提要求、常见任务示例 |
| [接入 AI 客户端（MCP）](/user/mcp) | 客户端配置与本地模型初始化 |
| [配置与参数](/user/configuration) | 环境变量、坐标标尺、云端模型端点 |
| [安全与急停](/user/safety) | 急停、接管让权与危险操作确认 |
| [名词解释](/user/glossary) | MCP、OCR、坐标标尺等术语解释 |
| [MCP 参数与工具参考](/dev/reference) | 全部启动参数、工具入参与返回字段、子命令参数 |
| [架构与原理](/dev/architecture) | 总体架构、数据流与关键实现 |
| [语义定位与图标检测](/dev/semantic-locate) | OCR、图标检测、AT-SPI2 与 Set-of-Mark 设计 |
| [性能分析与优化](/dev/performance) | 真实任务日志的瓶颈结论与优化项 |
