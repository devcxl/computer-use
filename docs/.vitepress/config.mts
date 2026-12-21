import { defineConfig } from 'vitepress'

export default defineConfig({
  lang: 'zh-CN',
  title: 'computer-use',
  description: '轻量级 Linux X11 桌面自动化与 MCP Server（Go + MIT-SHM + 内嵌 ONNX OCR/图标检测 + AT-SPI2）',
  base: process.env.VITEPRESS_BASE || '/',
  lastUpdated: true,

  themeConfig: {
    nav: [
      { text: '首页', link: '/' },
      { text: '使用指南', link: '/guide/getting-started' },
      { text: 'MCP 接入', link: '/guide/mcp' },
      { text: '配置指南', link: '/guide/configuration' },
      { text: '安全机制', link: '/guide/safety' },
      { text: '架构设计', link: '/guide/architecture' }
    ],

    sidebar: [
      {
        text: '入门与使用',
        items: [
          { text: '快速开始与使用指南', link: '/guide/getting-started' },
          { text: 'MCP 模式（外部 Agent 接入）', link: '/guide/mcp' },
          { text: '配置指南（云端 VLM / 参数）', link: '/guide/configuration' }
        ]
      },
      {
        text: '核心机制',
        items: [
          { text: '安全护栏与急停', link: '/guide/safety' },
          { text: '架构与实现原理', link: '/guide/architecture' },
          { text: 'MCP 调用性能分析与加速优化', link: '/guide/performance' },
          { text: '语义定位、图标检测与 AT-SPI2', link: '/guide/semantic-locate' }
        ]
      }
    ],

    socialLinks: [
      { icon: 'github', link: 'https://github.com/devcxl/computer-use' }
    ],

    search: {
      provider: 'local'
    },

    outline: {
      label: '本页目录',
      level: [2, 3]
    },

    docFooter: {
      prev: '上一页',
      next: '下一页'
    },

    lastUpdated: {
      text: '最后更新于'
    },

    footer: {
      message: '基于 Go + 纯 Go X11 (xgb) 构建',
      copyright: 'Copyright © 2026 devcxl'
    }
  }
})
