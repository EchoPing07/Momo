# momo

**拟人化、以人为中心、极简微内核**的 Go 语言轻量级插件化聊天 Agent 框架（默认智能体：**毛毛**）。

详细架构设计请参阅 [docs/design.md](docs/design.md)。

---

## 核心特点

- **以「人」为中心的明文通讯录**：打破平台账号隔阂，跨渠道账号统一映射到同一张个人名片（Markdown + YAML Frontmatter），长期记忆跟着人走，群聊拥有独立群名片；统筹者可直接用文本编辑器或 Obsidian 查看与修改。
- **三层大脑 + 做梦模式**：
  - **决策层（Planner）**：结合名片与上下文自主判断沉默（`ignore`）、调工具（`use_tool`）或回复（`reply`）。
  - **回复层（Replyer）**：专注自然口语表达，无客服腔。
  - **长记忆层（Memory / Dream）**：会话安静 5 分钟后自动触发做梦复盘，将新增对话提炼合并进名片的 `## 长期记忆` 区（严守只读边界，绝不篡改账号绑定与人工备注）。
- **极简微内核 + 四插槽全插件化**：
  - 核心仅保留会话 Actor（串行化 + 打断取消 + 未回复批次保留）、流水线调度与三层大脑。
  - 四个固定插槽：`on_inbound`（支持 `pass` / `drop` / `hold` + `core.emit_batch`）、`before_think`、`before_send`、`on_idle`。
  - 支持**内置插件**（防抖攒批、记忆注入、短句拆分、做梦复盘）与**外部子进程插件**（放入 `plugins/` 目录重启即加载，走 `stdio JSON-RPC 2.0`，支持 Python / Node.js / Go 等任意语言）。
- **控制台与多渠道解耦**：内置 `go:embed` 零依赖 Web 控制台（总览与渠道 / 插件中心 / 通讯录与做梦 / 对话与透视 / 系统设置），所有聊天渠道通过统一注册表挂载（当前内置 WebChat 渠道，预留 QQ 官方机器人等扩展）。

---

## 快速开始

### 1. 准备配置

```bash
cp config.example.yaml config.yaml
```

编辑 `config.yaml`，填入 OpenAI 兼容的 `base_url`、`api_key`、`model`（默认以 `deepseek-v4.1-flash` 为开发基准）以及控制台密码（默认 `password`）。

### 2. 本地运行

```bash
go run ./cmd/momo -config config.yaml
```

浏览器打开 `http://127.0.0.1:10088` 即可登录控制台。

### 3. Linux 单二进制交叉编译

```bash
# Linux amd64
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w" -o dist/momo-linux-amd64 ./cmd/momo

# Linux arm64
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="-s -w" -o dist/momo-linux-arm64 ./cmd/momo
```

### 4. 运行测试

```bash
go test -v ./...
```
