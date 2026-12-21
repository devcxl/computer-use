---
layout: home

hero:
  name: "computer-use"
  text: "轻量级 Linux X11 桌面自动化"
  tagline: Go 单二进制 MCP Server · MIT-SHM 极速截屏 · 内嵌 ONNX PP-OCRv4 & OmniParser 图标检测 · AT-SPI2 无障碍树
  actions:
    - theme: brand
      text: 快速开始
      link: /guide/getting-started
    - theme: alt
      text: MCP 外部 Agent 接入
      link: /guide/mcp
    - theme: alt
      text: 配置指南
      link: /guide/configuration
    - theme: alt
      text: 架构设计
      link: /guide/architecture

features:
  - title: 零侧车内嵌 AI 定位
    details: 进程内直连系统 ONNX Runtime（优先 CUDA 自动回退 CPU），内置 PP-OCRv4 中文识别 + OmniParser 图标/开关检测 + Linux AT-SPI2 无障碍树，支持 click_text、click_near 与 Set-of-Mark（mark_id）零误差点击；同时保留 CGO_ENABLED=0 静态构建。
  - title: 原生 X11 MIT-SHM + 终端特判
    details: 通过纯 Go xgb 直连 X Server，MIT-SHM 共享内存零拷贝截屏、EWMH 窗口枚举/唤起与 XTEST 批量鼠键注入；内置 xsel 剪贴板读取与终端 Ctrl+Shift+V 自动切换。
  - title: 高内聚 MCP 工具与防错机制
    details: 仅暴露 4 个工具（desktop_windows / state / action / sequence），支持批量动作、局部指纹防过期校验（stale_target）、点空安全纠偏（nearby_targets）与双阶段自适应帧差等待。
  - title: 双保险急停、接管让权与规则门控
    details: 30ms QueryKeymap 急停热键（默认 Super+F12，穿透菜单/全屏 Grab）+ 左上角 Fail-safe 永久熔断；用户物理动鼠标即柔和让权（user_takeover）；黑名单热键、危险区与破坏性按钮关键词确认。
---
