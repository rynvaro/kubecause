# KubeCause

**An AI agent for Kubernetes troubleshooting and human-approved remediation.**

Investigate Kubernetes incidents through natural language, gather evidence from cluster resources, events and logs, and turn diagnostic findings into reviewable remediation proposals. KubeCause combines LLM tool calling, runbook retrieval and an approval-based execution workflow.

English | [简体中文](README.zh-CN.md)

[Demo](#demo) · [Quick start](#quick-start) · [Features](#features) · [Architecture](#architecture) · [Roadmap](ROADMAP.md)

> **Development status:** KubeCause is under active development. It is intended for local demonstrations and technical evaluation, not production use. The API does not yet provide user authentication or approval authorization.

## Demo

https://github.com/user-attachments/assets/270dff5f-017c-4b61-9ba7-34132ec58207

[Open the demo video directly](https://github.com/user-attachments/assets/270dff5f-017c-4b61-9ba7-34132ec58207).

The recording demonstrates conversational diagnosis, agent tool calls and structured results. The current Web UI and demo are primarily in Chinese.

## Quick start

### Local demo — no cluster or API key required

Requires **Go 1.25+**. The repository includes the built Web UI, so Node.js is not required unless you rebuild the frontend.

```bash
git clone https://github.com/rynvaro/kubecause.git
cd kubecause

KUBE_MODE=fake MODEL_MODE=stub ADDR=127.0.0.1:8080 go run ./cmd/server
```

Open [http://localhost:8080](http://localhost:8080).

Try these prompts in the built-in demo:

| Example prompt | What it demonstrates |
| --- | --- |
| 当前集群状态怎么样？ | Cluster overview |
| demo 命名空间里有哪些异常 Pod？ | Discovery of unhealthy Pods |
| demo-api 为什么一直重启？ | Investigation of repeated container restarts |

The stub model uses deterministic rules and the fake client uses simulated cluster data. This mode demonstrates the workflow, not the diagnostic accuracy of a real LLM. The example prompts are in Chinese to match the current stub implementation.

### Connect to a real cluster and LLM

Use an **isolated test cluster** and confirm your kubeconfig context before starting. Configure least-privilege credentials and do not expose the API to the public internet.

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

Other OpenAI-compatible Chat Completions providers can be configured through the base URL, model name and API key. Tool-calling compatibility depends on the provider. Keep API keys in environment variables; never commit them.

Optional Linux node diagnostics use a separate MCP Server. Build it with `go build -o mcp-server ./cmd/mcp-server` and enable it with `MCP_NODE_TOOLS=1` when the necessary permissions are available. The MCP implementation creates temporary node debug Pods, so review its security requirements before enabling it.

See the [setup and demo guide](docs/getting-started.md) and [MCP integration guide](docs/mcp-client.md) for more details (Chinese).

## Features

- **Conversational diagnosis** — investigate workloads, Pods, events and logs with natural-language follow-up questions.
- **Agent tool calling** — select Kubernetes and runbook tools dynamically, execute multiple tool calls from a single model response, and feed their results back to the model.
- **Context management** — retain recent messages, automatically summarize older conversations, and persist the rolling summary and full history in SQLite.
- **Runbook retrieval (RAG)** — search troubleshooting guides using SQLite FTS5, with keyword-based fallback.
- **MCP integration** — discover and invoke five Linux node diagnostic tools through a separate MCP Server.
- **Human-approved remediation** — create Deployment patch or creation proposals, validate and execute approved changes, and verify the result.
- **Persistent diagnostics** — store diagnostic tasks, execution steps, evidence, approval decisions and execution state; recover unfinished tasks on startup.
- **Usage and visibility** — track model token usage, inspect tool execution history and view structured results in the Web UI.

## How it works

KubeCause separates conversational investigation from the controlled execution of changes.

```mermaid
flowchart TD
    U["User / Web UI"] --> C["Conversational agent"]
    C --> L["LLM tool-calling loop"]
    L --> T["Kubernetes queries / MCP / runbooks"]
    T --> L
    L --> R["Findings and proposed remediation"]
    R -->|"User creates a task"| D["Persistent diagnostic task"]
    U -->|"Submit a diagnostic task"| D
    D --> W["Worker / diagnostic agent"]
    W --> P["Remediation proposal"]
    P --> A{"Human approval"}
    A -->|"Approved"| V["Validation and dry-run"]
    V --> E["Execute and verify"]
    A -->|"Rejected"| X["No change"]
```

Conversation mode does not directly apply workload changes. A proposed change must enter the formal task and approval workflow before execution. Optional MCP diagnostics may create temporary debug Pods.

## Architecture

```mermaid
flowchart TD
    UI["React + TypeScript Web UI"] --> API["Go HTTP API"]
    API --> Chat["Chat service"]
    API --> Worker["Persistent tasks / Worker"]
    Chat --> Model["OpenAI-compatible model adapter"]
    Worker --> Model
    Chat --> Tools["Diagnostic tools"]
    Worker --> Tools
    Tools --> K8s["Kubernetes client-go"]
    Tools --> RAG["Runbooks / SQLite FTS5"]
    Tools --> MCP["MCP client / Linux node server"]
    Chat --> DB[("SQLite")]
    Worker --> DB
    Worker --> Repair["Approved repair executor"]
    Repair --> K8s
```

The API and background worker run in a single Go service, which also serves the embedded frontend. The optional Linux node MCP Server runs as a separate process over stdio.

For a more detailed diagram, see the [architecture overview](docs/architecture.svg) (Chinese).

## Example scenarios

| Scenario | Diagnostic evidence |
| --- | --- |
| OOMKilled | Container termination state, restart counts and resource limits |
| ImagePullBackOff | Container image, tags and pull events |
| Probe failure | Probe configuration, events and workload status |

See the [demo setup guide](docs/getting-started.md) for reproducible kind examples.

## Security and limitations

- Workload changes require human approval. The model does not have unrestricted write access to Kubernetes.
- Supported writes are limited to allowed Deployment patch fields and constrained Deployment creation. Writes to system namespaces are blocked.
- The executor validates the target and proposed changes, uses dry-run checks and verifies execution results. A successful rollout does not necessarily mean the underlying incident is resolved.
- Separate kubeconfigs can be used for read and repair operations; Kubernetes RBAC remains the actual permission boundary.
- Node diagnostics may create privileged temporary debug Pods. Keep this capability disabled unless the environment and credentials are suitable.
- The current API has **no user authentication or approval authorization**. Keep it within a trusted, isolated environment; do not deploy it publicly with cluster write access.

See [technical notes and security constraints](docs/technical-notes.md) (Chinese).

## Development

```bash
make test       # Go tests
make vet        # Static checks
make build      # Build checks
make eval       # Offline evaluation with the stub model
make frontend   # Rebuild the Web UI (requires Node.js/npm)
```

## Documentation and roadmap

| Document | Description |
| --- | --- |
| [Getting started](docs/getting-started.md) | Installation, configuration, kind demos and REST API (Chinese) |
| [Technical notes](docs/technical-notes.md) | Design decisions and safety constraints (Chinese) |
| [MCP client](docs/mcp-client.md) · [Linux MCP Server](docs/mcp-linux.md) | Node diagnostic integration and permissions (Chinese) |
| [Roadmap](ROADMAP.md) | Current progress and planned capabilities (Chinese) |
| [Changelog](CHANGELOG.md) | Version history (Chinese) |

Planned work includes SSE streaming, detailed model-call tracing and cost analysis, token budgets, enhanced knowledge retrieval, and a standalone Kubernetes MCP Server. See the [roadmap](ROADMAP.md) for the full plan.

Feedback, reproducible incident examples and contributions are welcome via [GitHub Issues](https://github.com/rynvaro/kubecause/issues).
