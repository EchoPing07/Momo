# momo 轻量级插件化聊天 Agent 框架设计文档

> **项目名**：`momo`（框架） / **默认智能体**：`毛毛`  
> **目标运行环境**：Linux（单二进制部署，开发期支持跨平台调试）  
> **技术栈**：Go + 原生内嵌 WebUI（`go:embed`，零前端构建依赖）+ OpenAI 兼容 LLM API（以 `DeepSeek v4.1 Flash` 为开发基准）

---

## 1. 核心设计哲学

1. **像人一样用手机**：毛毛不是“一问一答”的被动客服，而是一个拿着手机、翻着通讯录的独立个体——自己看消息、决定回不回、用哪个软件回，安静下来后再整理自己的备忘录（做梦复盘）。
2. **极简微内核**：框架核心只提供最稳固的运转骨架（认人、并发防打断、三层大脑调度、四插槽流水线、子进程插件宿主），**不内置复杂花哨玩法**，把所有拟人化体验与扩展能力交给插件。
3. **全局明文可控**：通讯录、人物记忆、群名片、毛毛人设、表情包索引、开关配置全部采用人眼可直接查看和编辑的明文格式（Markdown / YAML / JSONL），彻底消除黑盒。
4. **插件生态对非 Go 开发者友好**：不采用 Go 原生 `plugin` 动态库，采用**外部子进程插件**机制——任何语言（Python / Node.js / Go / Shell）都能写插件，用户只需把插件目录放进 `plugins/` 并**重启即加载**。

---

## 2. 系统总体架构

整个框架由**三大核心模块**与**插件宿主**构成，职责清晰、互不越权：

```mermaid
flowchart TB
    Dashboard["启动器 Web 控制台 (internal/dashboard)<br/>总览/渠道 · 插件中心 · 通讯录/做梦 · 实时对话/透视 · 模型设置"]

    subgraph Channels["外部/内置聊天渠道 (统一 Channel 注册表)"]
        WebChat["WebChat 网页对话渠道"]
        QQ["QQ 官方机器人渠道"]
        MoreCh["更多渠道 (微信 / Telegram / 外部渠道插件)"]
    end

    Launcher["启动器 (internal/launcher)<br/>配置装配 · 渠道注册表 · 插件托管 · 控制台托管 · 空闲闹钟"]

    subgraph Comm["通讯器 (internal/comm)"]
        Adapter["渠道适配层 (统一 Channel 接口与消息模型)"]
        Contacts["明文通讯录 (人名片 / 群名片 / 账号映射)"]
    end

    subgraph Core["最小核心 (internal/core)"]
        Actor["会话 Actor (串行化 · 打断取消，不含防抖逻辑)"]
        Pipeline["四插槽流水线"]
        Brains["三层大脑 (决策层 / 回复层 / 长记忆层)"]
    end

    subgraph Plugins["插件宿主 (internal/plugin)"]
        Builtin["内置默认插件 (含可替换防抖插件)"]
        External["外部子进程插件 (plugins/* · stdio JSON-RPC)"]
    end

    Dashboard <--> Launcher
    Dashboard <--> WebChat
    Channels <--> Adapter
    Adapter <--> Contacts
    Comm <--> Actor
    Actor --> Pipeline
    Pipeline <--> Brains
    Pipeline <--> Plugins
    Launcher --> Channels
    Launcher --> Plugins
    Launcher -- "空闲/定时唤醒 (on_idle)" --> Core
```

### 模块职责与边界

| 模块 | 目录 | 核心职责 | 严守的边界 |
| :--- | :--- | :--- | :--- |
| **启动器** | `internal/launcher` | 加载 `config.yaml`，通过统一注册表装配渠道与插件，托管 Web 控制台（Dashboard），维护空闲/定时做梦闹钟与优雅退出。 | 只做总装、托管与唤醒，不写业务逻辑，不把某个聊天渠道写死成系统主体。 |
| **控制台** | `internal/dashboard` | 提供面向统筹者的轻量 Web 管理台（渠道总览、插件中心、通讯录与做梦、实时对话与决策透视、模型设置），前端 `go:embed` 零构建依赖。 | 只是管理与观察视图；不直接替代聊天渠道，WebChat 只是挂载进来的一个普通渠道。 |
| **通讯器** | `internal/comm` | 管理明文通讯录（人/群）与各类聊天渠道（WebChat / QQ 官方等），将平台原始消息转换为统一 `Message`，将发信请求送达目标渠道。 | **绝不掺杂任何思考与决策逻辑**，只管认人、存名片和传话。 |
| **最小核心** | `internal/core` | 管理会话级协程与打断机制、执行四插槽流水线、调度三层大脑 API、执行带停顿节奏的发信队列。 | **极简无玩法**：不写死防抖计时器、表情包、防刷屏或拆句规则。 |
| **插件宿主** | `internal/plugin` | 统一抽象内置插件与外部子进程插件，负责 `plugin.yaml` 扫描、子进程生命周期管理、stdio JSON-RPC 通信、故障隔离与 `core.*` 能力反调。 | 保证单插件异常不拖垮主进程。 |

---

## 3. 以“人”为中心的通讯器与明文存储

### 3.1 数据目录结构

所有持久化状态均以明文保存在 `data/` 目录下，统筹者可直接用编辑器或 Obsidian 查看、修改：

```text
data/
├── self.md                     # 毛毛的自我设定：人设、性格、底线、近期日记
├── people/                     # 个人通讯录：一人一档
│   ├── zhangsan.md
│   └── stranger_a1b2c3.md      # 陌生人自动生成的临时名片
├── groups/                     # 群聊通讯录：一群一档
│   └── dorm_404.md
├── logs/                       # 近期对话流水（JSONL）+ 复盘游标
│   ├── dm_zhangsan.jsonl
│   ├── group_dorm_404.jsonl
│   └── cursors.yaml            # 记录每个会话长记忆层复盘到的行号/时间戳
└── stickers/                   # 表情包插件数据目录
    ├── inbox/                  # 待整理区（手动拖入导入，或收信时自动保存）
    ├── library/                # 已归档图库
    └── index.yaml              # 模型总结分类后的明文索引
```

### 3.2 明文名片规范（划清“人写区”与“AI 写区”）

为了防止后台记忆整理出现模型幻觉、意外覆盖账号绑定或人工规则，名片采用 **YAML Frontmatter + 分区 Markdown**，程序强制锁定权限边界：

**个人名片示例（`data/people/zhangsan.md`）**：
```markdown
---
id: zhangsan
name: 张三
aliases: ["三哥", "老张"]
relation: 大学室友
accounts:
  webui: "user_zhangsan"
  qq: "QQ_OPENID_8F9A2B..."
---

## 统筹者备注
<!-- 只读区：仅人工编辑，AI 与长记忆层严禁修改 -->
说话爱反讽，喜欢开玩笑，别把他的吐槽当真。

## 长期记忆
<!-- AI 维护区：由长记忆层在做梦模式中自动更新与精简 -->
- 性格外向，喜欢打篮球和聊后端技术。
- 2026-12：正在准备换工作，投了几家 Go 岗位。
- 聊天习惯：不喜欢官方客套语气，偏爱熊猫头表情包。
```

**群名片示例（`data/groups/dorm_404.md`）**：
```markdown
---
id: dorm_404
name: 404 宿舍群
accounts:
  webui: "group_dorm_404"
  qq: "QQ_GROUP_OPENID_3C4D..."
---

## 群规与统筹者备注
<!-- 只读区：仅人工编辑 -->
不要在群里泄露私聊秘密；平时说话随意点，别刷屏。

## 群记忆与共同梗
<!-- AI 维护区：由长记忆层自动维护 -->
- 群氛围轻松互损。
- 共同梗：每周四固定有人发“疯狂星期四 V 我 50”。
```

### 3.3 通讯录运行规则

- **跨渠道认人**：消息到达时，通讯器按 `(channel, platform_user_id)` 反查 `people/*.md` 中的 `accounts`，命中即还原为统一 `Person`。群聊同时加载对应 `Group` 名片。
- **陌生人机制**：未命中时，自动创建 `people/stranger_<shortid>.md` 并立即正常互动。日后若确认是熟人小号，统筹者只需将该 `accounts` 行剪贴到熟人名片并删除临时文件即可完成合并。
- **热感知与原子写入**：
  - 读取名片时检查文件修改时间（mtime），人工修改明文后无需重启立刻生效。
  - 程序写入名片统一采用“写临时文件 → `os.Rename` 原子替换”，避免并发读写造成文件损坏。
- **自然路由原则**：默认“从哪来回哪去”；仅当决策层显式指定目标渠道（如跨端提醒或主动联系）时，通讯器才按目标名片的 `accounts` 切换渠道发送。

---

## 4. 统一消息模型与多模态约定

### 4.1 统一消息结构

从第一天起采用多模态段落切片（`Segments`），避免后续支持图片、表情包、视频时重构核心：

```go
type SegmentType string

const (
    SegText    SegmentType = "text"
    SegImage   SegmentType = "image"   // 普通图片（本地路径或 URL）
    SegSticker SegmentType = "sticker" // 表情包（可带本地缓存路径）
    SegVideo   SegmentType = "video"   // 视频（核心暂保留，未来由 on_inbound 插件处理）
    SegReply   SegmentType = "reply"   // 引用某条历史消息 ID
    SegMention SegmentType = "mention" // @某人（统一映射为 PersonID）
)

type Segment struct {
    Type SegmentType    `json:"type"`
    Text string         `json:"text,omitempty"`
    URL  string         `json:"url,omitempty"`
    Path string         `json:"path,omitempty"` // 下载到本地缓存后的路径
    Meta map[string]any `json:"meta,omitempty"`
}

type Message struct {
    ID          string         `json:"id"`
    Channel     string         `json:"channel"`            // "webui" | "qq"
    ConvKey     string         `json:"conv_key"`           // "dm:<person_id>" | "group:<group_id>"
    SenderID    string         `json:"sender_id"`          // 统一 PersonID
    GroupID     string         `json:"group_id,omitempty"` // 私聊为空
    Segments    []Segment      `json:"segments"`
    Timestamp   time.Time      `json:"timestamp"`
    PlatformRaw map[string]any `json:"platform_raw,omitempty"`
}
```

### 4.2 多模态处理策略（以 DeepSeek v4.1 Flash 为基准）

- **图片 & 表情包（`image` / `sticker`）**：核心直接将其组织为 OpenAI 兼容的多模态消息内容（`image_url` / base64）传给大模型，原生看图，无需额外转述。
- **视频（`video`）**：当前阶段核心仅在消息结构中保留该段（喂给模型时可转为占位提示 `[收到一段视频]`），待后续需要时通过外部 `on_inbound` 插件做抽帧或摘要回填，核心无需改动。

### 4.3 控制台与多渠道解耦

为了方便后续平滑接入 QQ、微信、Telegram 等任意数量的聊天平台，框架明确区分 **Web 控制台（Dashboard）** 与 **聊天渠道（Channel）**：

1. **Web 控制台（`internal/dashboard`，默认端口 `10088`）**：
   - 前端使用极简原生 HTML/CSS/JS，通过 Go `//go:embed` 直接打进单一二进制，零 Node 环境依赖，支持轻量密码鉴权（默认 `password`）。
   - 采用清晰的一级模块导航，而非“纯网页聊天室”：
     - **渠道总览（Channels）**：统一查看所有已注册渠道（WebChat、QQ 官方等）的在线状态、能力与开关配置。
     - **插件中心（Plugins）**：查看内置与 `plugins/` 外部子进程插件列表、挂载插槽、实时运行状态，支持在线开关与调整参数（如防抖等待秒数）。
     - **通讯录 & 做梦（Contacts & Dream）**：集中管理 `self.md`、人物名片（方便跨渠道账号绑定）、群名片、做梦日志与手动触发复盘。
     - **对话 & 透视（Chat）**：提供 WebChat 交互测试，同时支持实时旁观来自任意渠道的对话流与决策层 JSON 透视。
     - **系统设置（Settings）**：统一管理三层大脑 API（`planner` / `replyer` / `memory`）与做梦参数。
2. **首批渠道（通过 `launcher` 渠道注册表按配置装配）**：
   - **WebChat 渠道（`webchat` / `webui`）**：挂接在控制台中的轻量模拟对话渠道（支持私聊、多角色模拟群聊、发图）。
   - **QQ 官方机器人渠道（`qq`，第四阶段接入）**：支持接收群聊全量消息与私聊消息、主动发信、图文与表情包收发，平台 ID 在通讯录 `accounts.qq` 中统一映射。

---

## 5. 三层大脑与「做梦模式」

框架在 Go 内部只封装**一套 OpenAI 兼容的 LLM 客户端**，但按认知职责拆分为三个可独立配置模型和参数的层级：

| 大脑层级 | 配置键 | 核心职责 | 模型选择倾向 |
| :--- | :--- | :--- | :--- |
| **决策层 (Planner)** | `llm.planner` | 看消息、名片和最近上下文，输出结构化 JSON 决定行动（沉默 / 调工具 / 回复谁、在哪个渠道回、大概要表达什么）。 | 速度快、便宜、JSON 遵循稳定（低温度 `~0.3`） |
| **回复层 (Replyer)** | `llm.replyer` | 带着决策层给出的 `intent`（表达意图）和毛毛人设，专心说人话，不背任何 JSON 或工具格式包袱。 | 文风自然、活人感强、无 AI 客服味（中高温度 `~0.85`） |
| **长记忆层 (Memory)** | `llm.memory` | 在后台“做梦模式”中异步复盘新对话，提炼长期事实、关系变化、群梗并精简名片；也供表情包插件做图库总结分类。 | 归纳准确、不胡编、抗遗忘（低温度 `~0.2`） |

### 5.1 前台对话流（决策层 + 回复层）

```mermaid
sequenceDiagram
    participant U as 消息流 (已合并攒批)
    participant P as 决策层 (Planner)
    participant T as 工具插件 (before_think)
    participant R as 回复层 (Replyer)
    participant S as 发信前插件 (before_send)
    participant C as 通讯器 (Channel)

    U->>P: 人设 + 名片 + 近期对话 + 可用工具清单
    loop Agent 循环 (最多 4 步)
        P-->>P: 输出结构化 JSON 决策
        alt action == "use_tool"
            P->>T: 调用指定工具 (参数)
            T-->>P: 返回工具结果，继续决策
        else action == "ignore"
            P-->>U: 决定沉默不打扰，结束本轮
        else action == "reply"
            P->>R: 下发 1..N 个 ReplyIntent (目标/渠道/表达意图)
        end
    end
    R->>S: 生成自然口语回复文本
    S->>C: 拆分为带停顿节奏的气泡队列 + 可选表情包，按序发送
```

**决策层输出 JSON 契约（示例）**：
```json
{
  "thought": "张三在宿舍群问周末打不打球，我顺便答应他，再私聊提醒他别忘了带护膝。",
  "actions": [
    {
      "type": "reply",
      "target_conv": "current",
      "intent": "爽快答应周六下午打球，顺便调侃他上次鸽了大家"
    },
    {
      "type": "reply",
      "target_person": "zhangsan",
      "target_channel": "qq",
      "intent": "私聊提醒他把上次落我这儿的护膝拿回去"
    }
  ]
}
```
支持的动作类型仅 3 种，保持极简：
- `ignore`：已读不回 / 群聊潜水，结束本轮。
- `use_tool`：指定 `tool_name` 与 `args`，由核心转发给对应插件执行，将结果喂回决策层（单轮最多循环 4 次防死循环）。
- `reply`：指定回复目标与 `intent`，交由回复层生成自然回复。

### 5.2 毛毛的「做梦模式」（极简记忆整理）

借鉴类似 Claude Code Dream 模式的思路，**不上向量数据库、不上复杂图谱**，纯明文 + 游标实现稳定长记忆：

1. **小憩整理（会话级，默认开启）**：
   - 每个会话维护一个 **5 分钟空闲计时器**（只要有新消息进来即重置）。
   - 当会话安静满 5 分钟，且自 `cursors.yaml` 记录的位置之后存在未整理的新消息时，启动器触发 `on_idle`（小憩事件）：
     1. 读取该会话游标之后的新对话流水（`logs/<conv>.jsonl`）。
     2. 读取相关个人名片与群名片的 `## 长期记忆` 区块。
     3. 调用 **长记忆层 API**，提炼新增事实/关系变化/群梗、合并过时或重复条目、丢弃无营养闲聊。
     4. 原子更新名片的 `## 长期记忆` 区块，并向前推进 `cursors.yaml` 游标。
     5. 输出一条简短的**梦境摘要**（记录进日志并推送到 WebUI 透视面板，方便统筹者随时审查）。
2. **深度做梦（全局级，可选定时如每日凌晨 04:00）**：
   - 触发所有挂载 `on_idle` 的后台维护插件（如表情包插件清理 `inbox/` 并分类打标）。
   - 让长记忆层回顾当天梦境摘要，更新毛毛自己的 `data/self.md` 近期日记。
3. **非阻塞保障**：
   - 做梦完全在后台异步运行；若整理过程中突然来了新消息，实时对话照常秒回，游标确保新消息留到下一轮再整理，绝不丢消息也不冲突。

---

## 6. 会话并发、插件化防抖与“活人感”打断机制

为了保持核心极薄并彻底杜绝“假合并 / 浪费 API”，最小核心与防抖插件职责完全拆开：

- **最小核心（Per-Conversation Actor，不含防抖逻辑）**：
  - 每个活跃会话（`ConvKey`）由一个轻量 goroutine 串行管理，只负责接收已就绪的消息批次（`[]Message`）并执行思考与发信。
  - **思考中 / 发信中被打断（Barge-in）**：每次思考与气泡队列发送都绑定一个独立的 `context.Context`。只要有新消息进入该会话，核心立即取消当前尚未完成的思考或剩余延时气泡队列。
  - **未回复消息回滚保护**：若上一轮思考在**发出任何一条回复气泡之前**就被新消息打断，核心保留该未回复批次，并自动合并进下一轮批次的头部，确保不会因为打字稍慢而漏掉前面几句。
- **防抖攒批完全作为独立插件（`on_inbound` 槽位）**：
  - 防抖插件收到单条消息后，向核心返回 `action: "hold"`（暂存扣留），由插件自身维护按会话隔离的缓冲队列与定时器（默认等待 `4500ms`，可在插件中心实时调整）。
  - 倒计时结束后，防抖插件主动调用核心回调 **`core.emit_batch(conv_key, messages)`**，把攒好的多条碎消息一次性送入核心执行思考。
  - 关闭防抖插件时，消息默认 `pass` 立即进入思考；未来也可零改核心，替换为外部 Python 写的“智能语义防抖插件”。

---

## 7. 全插件化体系：四插槽契约与子进程协议

### 7.1 四个固定插槽

同一个插件可以同时挂载多个插槽（例如表情包插件同时挂 1、3、4）。

| 插槽名 | 触发时机 | 输入 | 允许返回的结果 | 典型插件 |
| :--- | :--- | :--- | :--- | :--- |
| **`on_inbound`** | 通讯器认完人、进入核心前 | 单条 `Message` + 会话摘要 | `pass`（立即放行/可改写 `Segments`）、`drop`（丢弃过滤）、**`hold`（暂存扣留，稍后由插件主动回调 `core.emit_batch` 放行一批消息）** | 防抖攒批、防刷屏、偷存表情包、未来视频解析 |
| **`before_think`** | 决策层/回复层调用前，或决策层点名 `use_tool` 时 | 当前上下文 + 名片引用 / 工具调用参数 | 附加 Prompt 片段列表 / 工具执行结果文本 | 记忆注入、当前时间、查天气、搜网页 |
| **`before_send`** | 回复层刚生成原始文本后 | 原始回复文本 + 目标会话/情绪语境 | `[]OutgoingBubble`（可拆成多条气泡、设 `delay_ms` 停顿、附带图片/表情包，或拦截改写） | 短句拆分+打字延迟、表情包匹配、违禁词清洗 |
| **`on_idle`** | 会话安静 5 分钟（小憩）或定时节点（深度做梦） | 空闲事件类型 + 关联会话/全局状态 | 无阻塞执行；可通过核心回调更新记忆或提交主动发信意图 | 做梦记忆复盘、表情包后台分类、定时问候/提醒 |

### 7.2 外部子进程插件规范（重启即加载）

将插件文件夹放入 `plugins/<插件名>/`，重启 `momo` 即可自动扫描加载：

```text
plugins/
└── sticker_manager/
    ├── plugin.yaml      # 插件声明清单
    └── main.py          # 任意语言实现（Python / Node / Go 二进制等）
```

**`plugin.yaml` 示例**：
```yaml
name: sticker_manager
version: "0.1.0"
description: 表情包导入、自动偷图、视觉分类与聊天配图
command: ["python3", "main.py"]
hooks:
  - on_inbound
  - before_send
  - on_idle
# 若提供给决策层主动调用的工具，在此声明：
tools: []
```

### 7.3 极简双向通信协议（stdio JSON-RPC 2.0）

主程序与插件子进程之间通过 `stdin` / `stdout` 按**换行分隔的 JSON（NDJSON）**双向通信（`stderr` 归入插件日志）：

1. **主进程 → 插件（触发插槽）**：
   ```json
   {"jsonrpc":"2.0","id":1,"method":"hook.before_send","params":{"conv_key":"group:dorm_404","text":"行啊周六下午见，这次别再鸽了哈哈"}}
   ```
2. **插件 → 主进程（核心能力反调，无需插件自带 API Key）**：
   插件在处理期间可反向调用主进程暴露的有限安全能力：
   - `core.emit_batch`：将 `on_inbound` 暂存（`hold`）合并好的一批消息推送给最小核心执行思考（防抖攒批插件核心原语）。
   - `core.llm_call`：借用框架配置好的三层模型之一（如 `role: "memory"` + 图片路径），由主进程代发请求并返回结果。
   - `core.contact_get`：按需读取指定人或群的明文名片。
   - `core.proactive_send`：在 `on_idle` 后台任务中提交主动发消息意图（仍需经过通讯器与规则校验）。
3. **插件 → 主进程（返回插槽结果）**：
   ```json
   {"jsonrpc":"2.0","id":1,"result":{"bubbles":[{"text":"行啊周六下午见","delay_ms":600},{"text":"这次别再鸽了哈哈","delay_ms":900},{"sticker_path":"data/stickers/library/panda_glare.gif","delay_ms":500}]}}
   ```
4. **故障隔离**：单个插件超时（默认 15s）或进程异常退出时，主进程记录错误日志、跳过该插件继续执行流水线，并在后台按退避策略尝试重启子进程。

### 7.4 内置默认插件 vs 外部扩展插件

- **内置默认插件**（随 `momo` 打包，在 `config.yaml` 中一键 `enabled: true/false`）：
  1. `debounce`（连发攒批）
  2. `memory_inject`（名片与近期上下文注入）
  3. `dream_memory`（5 分钟安静做梦复盘）
  4. `human_split`（短句拆分与模拟打字停顿）
- **外部子进程插件**（放进 `plugins/` 重启加载，首批示范）：
  - `sticker_manager`（表情包导入 + 偷图 + 模型总结分类 + 发信配图）
  - 后续可自由扩展：查天气、视频解析、定时提醒、主动找人搭话等。

---

## 8. 配置文件规范（`config.yaml`）

```yaml
agent:
  name: "毛毛"
  data_dir: "./data"

llm:
  default:
    base_url: "https://api.deepseek.com/v1"
    api_key: "${DEEPSEEK_API_KEY}"
    model: "deepseek-v4.1-flash"
    timeout_sec: 30
  planner:
    temperature: 0.3
  replyer:
    temperature: 0.85
  memory:
    temperature: 0.2

dream:
  idle_minutes: 5          # 会话安静 5 分钟触发小憩复盘
  min_new_messages: 3      # 至少新增 3 条对话才复盘（防空转）
  deep_dream_cron: "0 4 * * *"  # 每天凌晨 4 点深度做梦（可留空关闭）

channels:
  webui:
    enabled: true
    addr: "127.0.0.1:8080"
  qq:
    enabled: false
    app_id: "${QQ_APP_ID}"
    client_secret: "${QQ_CLIENT_SECRET}"

plugins:
  dir: "./plugins"
  builtin:
    debounce:
      enabled: true
      wait_ms: 2500
    memory_inject:
      enabled: true
      recent_messages: 20
    dream_memory:
      enabled: true
    human_split:
      enabled: true
      min_delay_ms: 400
      max_delay_ms: 1500
```

---

## 9. Go 项目目录结构

```text
momo/
├── cmd/
│   └── momo/
│       └── main.go              # 极简入口，调用 launcher 启动
├── internal/
│   ├── config/                  # config.yaml 加载与环境变量展开
│   ├── launcher/                # 【启动器】渠道注册表、配置装配、信号退出、空闲/定时闹钟
│   ├── dashboard/               # 【Web 控制台】总览/渠道/插件/通讯录/对话透视/设置 (go:embed)
│   ├── comm/                    # 【通讯器】
│   │   ├── message.go           # 统一 Message / Segment 结构
│   │   ├── contact.go           # 明文通讯录读写（人/群、原子写入、热感知）
│   │   ├── channel.go           # Channel 渠道接口与注册表
│   │   ├── webchat/             # WebChat 网页对话渠道（普通渠道实现之一）
│   │   └── qq/                  # QQ 官方机器人渠道
│   ├── core/                    # 【最小核心】
│   │   ├── llm.go               # OpenAI 兼容多模态客户端
│   │   ├── brain.go             # 三层大脑（Planner / Replyer / Memory）
│   │   ├── session.go           # 会话 Actor（串行执行、打断取消、未回复批次保留，不含防抖）
│   │   └── pipeline.go          # 四插槽流水线调度（含 hold / emit_batch）
│   └── plugin/                  # 【插件宿主】
│       ├── types.go             # 插件接口与四插槽数据结构
│       ├── manager.go           # 扫描 plugins/、托管子进程与内置插件
│       ├── rpc.go               # stdio JSON-RPC 双向协议与 core.* 能力代理
│       └── builtin/             # 内置默认插件（攒批/记忆注入/做梦/拆句）
├── plugins/                     # 外部插件目录（重启即加载）
├── data/                        # 明文运行数据目录
├── docs/
│   └── design.md                # 本文档
├── config.example.yaml          # 配置模板
└── go.mod
```

---

## 10. 分阶段开发路线图（小步快跑）

| 阶段 | 目标 | 核心交付物 | 验收标准 |
| :--- | :--- | :--- | :--- |
| **Phase 1：最小闭环** | 跑通“认人 + 思考 + 透明透视” | Go 骨架、配置加载、明文通讯录、OpenAI 兼容客户端（支持图片直传）、Planner + Replyer、WebUI 聊天与透视面板 | 在浏览器和毛毛私聊/模拟群聊，实时看到命中的名片与决策层 JSON（能回也能潜水），手改名片立即生效。 |
| **Phase 2：活人感与做梦** | 跑通四插槽、并发打断与长记忆闭环 | 会话 Actor（防抖+打断）、四插槽流水线、4 个内置插件（攒批 / 记忆注入 / 短句拆分 / 5 分钟做梦复盘） | 连发多句会被合并；回复拆分带停顿且可被打断；安静 5 分钟后自动整理更新名片的 `## 长期记忆` 并展示梦境摘要。 |
| **Phase 3：子进程插件生态** | 验证“重启即加载 + 非 Go 可写” | `plugin.yaml` 扫描、stdio JSON-RPC 宿主、`core.llm_call` 反调代理、Python 版**表情包插件**（导入/偷图/模型分类/聊天配图） | 把表情包插件放入 `plugins/` 重启即生效，支持拖图导入、自动保存对方发的表情包、空闲整理索引并自动斗图。 |
| **Phase 4：QQ 官方渠道与部署** | 跨端认人与 Linux 上线 | QQ 官方机器人渠道（全量群聊 + 主动发信 + 图片/表情包）、Linux 单二进制构建与 systemd 部署文档 | 同一人在 QQ 与 WebUI 聊天被识别为同一个人，跨端记忆互通，稳定运行于 Linux 服务器。 |
