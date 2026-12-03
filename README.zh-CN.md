# KubeCause

**面向 Kubernetes 的 AI 故障诊断与人工审批式修复 Agent。**

通过自然语言排查 Kubernetes 故障，从集群资源、事件和日志中收集证据，将诊断结论转化为可审核的修复提案。KubeCause 将大模型工具调用、Runbook 检索和审批执行工作流结合在一起。

[English](README.md) | 简体中文

[演示](#演示) · [快速开始](#快速开始) · [核心能力](#核心能力) · [系统架构](#系统架构) · [Roadmap](ROADMAP.md)

> **开发状态：** 项目仍在开发中，主要用于本地演示和技术验证，不适合直接用于生产环境。当前 API 尚无用户身份认证与审批权限控制。

## 演示

https://github.com/user-attachments/assets/270dff5f-017c-4b61-9ba7-34132ec58207

[直接打开演示视频](https://github.com/user-attachments/assets/270dff5f-017c-4b61-9ba7-34132ec58207)。

录屏展示对话式故障诊断、Agent 工具调用和结构化结果。当前 Web UI 和演示主要使用中文。

## 快速开始

### 本地演示：无需集群或 API Key

要求 **Go 1.25+**。仓库已包含前端构建产物，除非需要重新构建前端，否则不需要 Node.js。

```bash
git clone https://github.com/rynvaro/kubecause.git
cd kubecause

KUBE_MODE=fake MODEL_MODE=stub ADDR=127.0.0.1:8080 go run ./cmd/server
```

打开 [http://localhost:8080](http://localhost:8080)，尝试以下问题：

| 示例问题 | 演示能力 |
| --- | --- |
| 当前集群状态怎么样？ | 集群总览 |
| demo 命名空间里有哪些异常 Pod？ | 发现异常 Pod |
| demo-api 为什么一直重启？ | 容器反复重启排查 |

Stub 模型采用确定性规则，fake 客户端使用模拟集群数据。此模式用于展示交互和执行流程，不代表真实 LLM 的诊断准确率。

### 接入真实集群和模型

请使用**隔离的测试集群**，启动前确认 kubeconfig 指向正确的集群，采用最小权限凭据，不要将 API 直接暴露到公网。

```bash
export KUBECONFIG="$HOME/.kube/config"
export MODEL_API_KEY="<your-api-key>"

KUBE_MODE=kubeconfig \
MODEL_MODE=real \
MODEL_BASE_URL=https://api.deepseek.com/v1 \
MODEL_NAME=deepseek-chat \
MCP_NODE_TOOLS=0 \
ADDR=127.0.0.1:8080 \
go run ./cmd/server
```

其他 OpenAI 兼容 Chat Completions 服务可通过模型地址、名称和 API Key 接入，工具调用兼容性以服务商实现为准。API Key 仅通过环境变量传递，不要提交到仓库。

可选的 Linux 节点诊断功能使用独立 MCP Server。执行 `go build -o mcp-server ./cmd/mcp-server` 编译，并在具备必要权限时设置 `MCP_NODE_TOOLS=1` 启用。MCP 实现会创建临时节点调试 Pod，启用前请阅读权限及安全说明。

更多信息见 [安装、配置与演示指南](docs/getting-started.md) 和 [MCP Client 接入](docs/mcp-client.md)。

## 核心能力

- **对话式诊断** — 通过自然语言查询工作负载、Pod、事件和日志，支持连续追问。
- **Agent 工具调用** — 动态选择 Kubernetes 和 Runbook 工具，支持一次模型响应中的多个工具调用，并将结果回传给模型。
- **上下文管理** — 保留近期消息，自动摘要较早的对话，SQLite 持久化滚动摘要及完整历史。
- **Runbook 检索（RAG）** — 使用 SQLite FTS5 检索排障手册，并支持关键词回退。
- **MCP 集成** — 通过独立 MCP Server 发现和调用五个 Linux 节点诊断工具。
- **人工审批式修复** — 生成 Deployment Patch 或创建提案，经审批后校验、执行和验证。
- **持久化诊断** — 保存诊断任务、执行步骤、证据、审批及执行状态，支持启动时恢复未完成任务。
- **用量与可观测性** — 统计模型 Token 用量，在 Web UI 中查看工具执行记录和结构化结果。

## 工作流程

KubeCause 将对话式排查与受控变更执行分离。

```mermaid
flowchart TD
    U["用户 / Web UI"] --> C["对话 Agent"]
    C --> L["LLM 工具调用循环"]
    L --> T["Kubernetes 查询 / MCP / Runbook"]
    T --> L
    L --> R["诊断结论与修复建议"]
    R -->|"用户创建正式任务"| D["持久化诊断任务"]
    U -->|"直接提交诊断任务"| D
    D --> W["Worker / 诊断 Agent"]
    W --> P["修复提案"]
    P --> A{"人工审批"}
    A -->|"批准"| V["安全校验与 Dry-run"]
    V --> E["执行与验证"]
    A -->|"拒绝"| X["不执行变更"]
```

对话模式不会直接修改工作负载。变更需要进入正式任务与审批流程后才能执行。可选的 MCP 节点诊断可能创建临时调试 Pod。

## 系统架构

![KubeCause 系统架构](docs/architecture.svg)

API 和后台 Worker 运行在同一个 Go 服务中，前端构建产物嵌入 Go 服务。可选的 Linux 节点 MCP Server 以独立进程运行，通过 stdio 连接。

主要模块包括 React + TypeScript Web UI、Go API、Chat/Agent、OpenAI 兼容模型适配层、Kubernetes client-go、MCP Client、SQLite/FTS5 及 Worker/Repair。

## 演示场景

| 场景 | 排查依据 |
| --- | --- |
| OOMKilled | 容器终止状态、重启次数、资源限制 |
| ImagePullBackOff | 容器镜像、Tag、拉取事件 |
| 探针失败 | 探针配置、事件、工作负载状态 |

可复现的 kind 示例见 [安装与演示指南](docs/getting-started.md)。

## 安全边界与限制

- 工作负载变更必须经过人工审批；模型不拥有任意 Kubernetes 写入能力。
- 写操作仅限允许的 Deployment Patch 字段和受约束的 Deployment 创建；禁止修改系统命名空间。
- 执行器对目标及变更内容进行校验，使用 Dry-run 检查并验证执行结果。Rollout 成功并不意味着业务故障已彻底解决。
- 读操作与修复操作可以使用不同 kubeconfig，实际权限仍由 Kubernetes RBAC 决定。
- 节点诊断可能创建具有特权的临时调试 Pod，仅在具备合适环境和权限时启用。
- 当前 API **尚无用户身份认证与审批权限控制**。请在可信的隔离环境内使用，不要在具备集群写权限的情况下直接暴露到公网。

详细约束见 [技术设计与安全说明](docs/technical-notes.md)。

## 开发与测试

```bash
make test       # Go 测试
make vet        # 静态检查
make build      # 构建检查
make eval       # Stub 模式离线评估
make frontend   # 重新构建前端（需要 Node.js/npm）
```

## 文档与计划

| 文档 | 说明 |
| --- | --- |
| [安装、配置与演示](docs/getting-started.md) | 安装配置、kind 演示和 REST API |
| [技术设计与安全约束](docs/technical-notes.md) | 设计决策及安全限制 |
| [MCP Client](docs/mcp-client.md) · [Linux MCP Server](docs/mcp-linux.md) | 节点诊断集成与权限 |
| [Roadmap](ROADMAP.md) | 当前进度和后续规划 |
| [Changelog](CHANGELOG.md) | 版本记录 |

后续计划包括 SSE 流式交互、详细模型调用追踪与成本分析、Token 预算控制、知识检索增强以及独立 Kubernetes MCP Server。完整规划见 [Roadmap](ROADMAP.md)。

欢迎通过 [GitHub Issues](https://github.com/rynvaro/kubecause/issues) 反馈问题、提供可复现的故障案例和改进建议。
