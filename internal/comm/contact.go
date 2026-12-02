package comm

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	PersonOwnerHeading         = "## 统筹者备注"
	PersonMemoryHeading        = "## 长期记忆" // legacy alias for PersonOverallMemoryHeading
	PersonOverallMemoryHeading = "## 总体记忆"
	PersonChannelMemoryHeading = "## 渠道记忆"
	GroupOwnerHeading          = "## 群规与统筹者备注"
	GroupMemoryHeading         = "## 群记忆与共同梗"

	personOwnerComment         = "<!-- 只读区：仅人工编辑，AI 与长记忆层严禁修改 -->"
	personMemoryComment        = "<!-- AI 维护区：由长记忆层在做梦模式中自动更新与精简 -->"
	personChannelMemoryComment = "<!-- AI 维护区：按渠道/会话隔离的近期语境记忆，由长记忆层自动维护 -->"
	groupOwnerComment          = "<!-- 只读区：仅人工编辑 -->"
	groupMemoryComment         = "<!-- AI 维护区：由长记忆层自动维护 -->"
)

type AccountBinding struct {
	Channel string `yaml:"channel" json:"channel"`
	Account string `yaml:"account" json:"account"`
}

type PersonFrontmatter struct {
	ID            string              `yaml:"id" json:"id"`
	Name          string              `yaml:"name" json:"name"`
	Aliases       []string            `yaml:"aliases,omitempty" json:"aliases,omitempty"`
	Relation      string              `yaml:"relation,omitempty" json:"relation,omitempty"`
	Accounts      map[string]string   `yaml:"accounts,omitempty" json:"accounts,omitempty"`
	ExtraAccounts map[string][]string `yaml:"extra_accounts,omitempty" json:"extra_accounts,omitempty"`
}

type Person struct {
	PersonFrontmatter `yaml:",inline"`
	Bindings          []AccountBinding  `json:"bindings,omitempty"`
	OwnerNotes        string            `json:"owner_notes"`
	LongTermMemory    string            `json:"long_term_memory"`
	ChannelMemories   map[string]string `json:"channel_memories,omitempty"`
	FilePath          string            `json:"file_path"`
	RawContent        string            `json:"raw_content,omitempty"`
	ModTime           time.Time         `json:"mod_time"`
}

type GroupFrontmatter struct {
	ID            string              `yaml:"id" json:"id"`
	Name          string              `yaml:"name" json:"name"`
	Accounts      map[string]string   `yaml:"accounts,omitempty" json:"accounts,omitempty"`
	ExtraAccounts map[string][]string `yaml:"extra_accounts,omitempty" json:"extra_accounts,omitempty"`
}

type Group struct {
	GroupFrontmatter `yaml:",inline"`
	Bindings         []AccountBinding `json:"bindings,omitempty"`
	OwnerNotes       string           `json:"owner_notes"`
	GroupMemory      string           `json:"group_memory"`
	FilePath         string           `json:"file_path"`
	RawContent       string           `json:"raw_content,omitempty"`
	ModTime          time.Time        `json:"mod_time"`
}

type PersonProfileUpdate struct {
	Name                   *string           `json:"name,omitempty"`
	Aliases                *[]string         `json:"aliases,omitempty"`
	Relation               *string           `json:"relation,omitempty"`
	Bindings               *[]AccountBinding `json:"bindings,omitempty"`
	OwnerNotes             *string           `json:"owner_notes,omitempty"`
	LongTermMemory         *string           `json:"long_term_memory,omitempty"`
	ChannelMemories        map[string]string `json:"channel_memories,omitempty"`
	ReplaceChannelMemories bool              `json:"replace_channel_memories,omitempty"`
}

type GroupProfileUpdate struct {
	Name        *string           `json:"name,omitempty"`
	Bindings    *[]AccountBinding `json:"bindings,omitempty"`
	OwnerNotes  *string           `json:"owner_notes,omitempty"`
	GroupMemory *string           `json:"group_memory,omitempty"`
}

type SelfProfile struct {
	Content  string    `json:"content"`
	FilePath string    `json:"file_path"`
	ModTime  time.Time `json:"mod_time"`
}

type CursorEntry struct {
	LastLine      int       `yaml:"last_line" json:"last_line"`
	LastTimestamp time.Time `yaml:"last_timestamp,omitempty" json:"last_timestamp,omitempty"`
	LastDreamAt   time.Time `yaml:"last_dream_at,omitempty" json:"last_dream_at,omitempty"`
	LastSummary   string    `yaml:"last_summary,omitempty" json:"last_summary,omitempty"`
}

type ContactManager struct {
	dataDir     string
	mu          sync.RWMutex
	logMu       sync.Mutex
	cursorMu    sync.Mutex
	personCache map[string]*Person
	groupCache  map[string]*Group
	selfCache   *SelfProfile
}

func NewContactManager(dataDir string) (*ContactManager, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "./data"
	}
	cm := &ContactManager{
		dataDir:     dataDir,
		personCache: make(map[string]*Person),
		groupCache:  make(map[string]*Group),
	}
	if err := cm.EnsureSeedData(); err != nil {
		return nil, err
	}
	return cm, nil
}

func (cm *ContactManager) DataDir() string { return cm.dataDir }

func (cm *ContactManager) EnsureSeedData() error {
	dirs := []string{
		cm.dataDir,
		filepath.Join(cm.dataDir, "people"),
		filepath.Join(cm.dataDir, "groups"),
		filepath.Join(cm.dataDir, "logs"),
		filepath.Join(cm.dataDir, "stickers", "inbox"),
		filepath.Join(cm.dataDir, "stickers", "library"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}

	selfPath := filepath.Join(cm.dataDir, "self.md")
	if _, err := os.Stat(selfPath); os.IsNotExist(err) {
		seedSelf := `# 毛毛（自我设定）

## 基本人设
- 名字：毛毛
- 性格：随和、有点小机灵、讲义气、偶尔爱吐槽和接梗，像一个拿着手机跟朋友聊天的真实小伙伴。
- 聊天风格：自然口语、短句为主、不端着、不打官腔、不说“作为AI助手”或“请问还有什么可以帮您”。

## 底线与原则
- 尊重朋友隐私，绝不在群聊里泄露私聊的秘密。
- 说话有分寸，开玩笑不人身攻击。
- 在群聊里如果话题跟自己无关、或者大家正在插科打诨没必要插嘴，可以选择潜水不回。

## 近期日记
- 刚刚开机，准备和朋友们在通讯录里好好相处。
`
		if err := atomicWriteFile(selfPath, []byte(seedSelf)); err != nil {
			return err
		}
	}

	zhangsanPath := filepath.Join(cm.dataDir, "people", "zhangsan.md")
	if _, err := os.Stat(zhangsanPath); os.IsNotExist(err) {
		seedZhangsan := `---
id: zhangsan
name: 张三
aliases: ["三哥", "老张"]
relation: 大学室友
accounts:
  webui: "user_zhangsan"
---

## 统筹者备注
<!-- 只读区：仅人工编辑，AI 与长记忆层严禁修改 -->
说话爱反讽，喜欢开玩笑，别把他的吐槽当真。

## 长期记忆
<!-- AI 维护区：由长记忆层在做梦模式中自动更新与精简 -->
- 性格外向，喜欢打篮球和聊后端技术。
- 聊天习惯：不喜欢官方客套语气，喜欢轻松互损。
`
		if err := atomicWriteFile(zhangsanPath, []byte(seedZhangsan)); err != nil {
			return err
		}
	}

	dormPath := filepath.Join(cm.dataDir, "groups", "dorm_404.md")
	if _, err := os.Stat(dormPath); os.IsNotExist(err) {
		seedDorm := `---
id: dorm_404
name: 404 宿舍群
accounts:
  webui: "group_dorm_404"
---

## 群规与统筹者备注
<!-- 只读区：仅人工编辑 -->
不要在群里泄露私聊秘密；平时说话随意点，别刷屏。

## 群记忆与共同梗
<!-- AI 维护区：由长记忆层自动维护 -->
- 群氛围轻松互损。
- 共同梗：每周四固定有人发“疯狂星期四 V 我 50”。
`
		if err := atomicWriteFile(dormPath, []byte(seedDorm)); err != nil {
			return err
		}
	}

	return nil
}

// GetSelf hot-reads data/self.md whenever its mtime changes.
func (cm *ContactManager) GetSelf() (*SelfProfile, error) {
	path := filepath.Join(cm.dataDir, "self.md")
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat self.md: %w", err)
	}

	cm.mu.RLock()
	if cm.selfCache != nil && cm.selfCache.ModTime.Equal(info.ModTime()) {
		cp := *cm.selfCache
		cm.mu.RUnlock()
		return &cp, nil
	}
	cm.mu.RUnlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	prof := &SelfProfile{
		Content:  strings.ReplaceAll(string(raw), "\r\n", "\n"),
		FilePath: path,
		ModTime:  info.ModTime(),
	}
	cm.mu.Lock()
	cm.selfCache = prof
	cm.mu.Unlock()
	cp := *prof
	return &cp, nil
}

func (cm *ContactManager) SaveRawSelf(content string) error {
	path := filepath.Join(cm.dataDir, "self.md")
	if err := atomicWriteFile(path, []byte(normalizeLF(content))); err != nil {
		return err
	}
	cm.mu.Lock()
	cm.selfCache = nil
	cm.mu.Unlock()
	return nil
}

func (cm *ContactManager) ListPeople() ([]*Person, error) {
	dir := filepath.Join(cm.dataDir, "people")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var list []*Person
	seenPaths := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		seenPaths[path] = struct{}{}
		p, err := cm.loadPersonFile(path)
		if err != nil {
			continue
		}
		list = append(list, p)
	}

	// Prune deleted files from cache
	cm.mu.Lock()
	for path := range cm.personCache {
		if _, ok := seenPaths[path]; !ok {
			delete(cm.personCache, path)
		}
	}
	cm.mu.Unlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list, nil
}

func (cm *ContactManager) loadPersonFile(path string) (*Person, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	cm.mu.RLock()
	if cached, ok := cm.personCache[path]; ok && cached.ModTime.Equal(info.ModTime()) {
		cp := clonePerson(cached)
		cm.mu.RUnlock()
		return cp, nil
	}
	cm.mu.RUnlock()

	rawBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p, err := ParsePersonMarkdown(string(rawBytes), path, info.ModTime())
	if err != nil {
		return nil, err
	}

	cm.mu.Lock()
	cm.personCache[path] = clonePerson(p)
	cm.mu.Unlock()
	return p, nil
}

func (cm *ContactManager) GetPerson(id string) (*Person, error) {
	people, err := cm.ListPeople()
	if err != nil {
		return nil, err
	}
	for _, p := range people {
		if p.ID == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("person %q not found", id)
}

func (cm *ContactManager) SaveRawPerson(id string, content string) error {
	var targetPath string
	if p, err := cm.GetPerson(id); err == nil {
		targetPath = p.FilePath
	} else {
		safeID := sanitizeID(id)
		if safeID == "" {
			return fmt.Errorf("invalid person id")
		}
		targetPath = filepath.Join(cm.dataDir, "people", safeID+".md")
	}
	if err := atomicWriteFile(targetPath, []byte(normalizeLF(content))); err != nil {
		return err
	}
	cm.mu.Lock()
	delete(cm.personCache, targetPath)
	cm.mu.Unlock()
	return nil
}

// NormalizeChannelName normalizes channel identifiers (e.g. legacy "webui" -> "webchat").
func NormalizeChannelName(channel string) string {
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "webui" {
		return "webchat"
	}
	return ch
}

// FormatMemoryScope produces a canonical per-channel memory scope key such as
// "webchat:dm", "qq:dm", or "qq:group:dorm_404".
func FormatMemoryScope(channel, convKey string) string {
	ch := NormalizeChannelName(channel)
	if ch == "" {
		ch = "unknown"
	}
	ck := strings.TrimSpace(convKey)
	if strings.HasPrefix(ck, "group:") {
		gid := strings.TrimSpace(strings.TrimPrefix(ck, "group:"))
		if gid != "" {
			return fmt.Sprintf("%s:group:%s", ch, gid)
		}
	}
	return fmt.Sprintf("%s:dm", ch)
}

func channelAccountKeys(channel string) []string {
	ch := strings.ToLower(strings.TrimSpace(channel))
	switch ch {
	case "webchat":
		return []string{"webchat", "webui"}
	case "webui":
		return []string{"webui", "webchat"}
	default:
		if ch == "" {
			return nil
		}
		return []string{ch}
	}
}

func matchChannelAccount(accounts map[string]string, extra map[string][]string, channel, platformID string) bool {
	platformID = strings.TrimSpace(platformID)
	if platformID == "" {
		return false
	}
	for _, k := range channelAccountKeys(channel) {
		if acc, ok := accounts[k]; ok && strings.TrimSpace(acc) == platformID {
			return true
		}
		for _, acc := range extra[k] {
			if strings.TrimSpace(acc) == platformID {
				return true
			}
		}
	}
	return false
}

func primaryChannelAccount(accounts map[string]string, extra map[string][]string, channel string) string {
	for _, k := range channelAccountKeys(channel) {
		if acc := strings.TrimSpace(accounts[k]); acc != "" {
			return acc
		}
	}
	for _, k := range channelAccountKeys(channel) {
		for _, acc := range extra[k] {
			if s := strings.TrimSpace(acc); s != "" {
				return s
			}
		}
	}
	return ""
}

func collectAllBindings(accounts map[string]string, extra map[string][]string) []AccountBinding {
	perChannel := make(map[string][]string)
	seen := make(map[string]map[string]struct{})
	add := func(rawCh, rawAcc string) {
		ch := NormalizeChannelName(rawCh)
		acc := strings.TrimSpace(rawAcc)
		if ch == "" || acc == "" {
			return
		}
		if seen[ch] == nil {
			seen[ch] = make(map[string]struct{})
		}
		if _, dup := seen[ch][acc]; dup {
			return
		}
		seen[ch][acc] = struct{}{}
		perChannel[ch] = append(perChannel[ch], acc)
	}

	// Primary accounts first (deterministic key order, with "webchat" before "webui")
	accKeys := make([]string, 0, len(accounts))
	for k := range accounts {
		accKeys = append(accKeys, k)
	}
	sort.Strings(accKeys)
	for _, k := range accKeys {
		add(k, accounts[k])
	}

	// Extra accounts next (deterministic key order)
	extraKeys := make([]string, 0, len(extra))
	for k := range extra {
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		for _, acc := range extra[k] {
			add(k, acc)
		}
	}

	channels := make([]string, 0, len(perChannel))
	for ch := range perChannel {
		channels = append(channels, ch)
	}
	sort.Strings(channels)

	var out []AccountBinding
	for _, ch := range channels {
		for _, acc := range perChannel[ch] {
			out = append(out, AccountBinding{Channel: ch, Account: acc})
		}
	}
	return out
}

func bindAccountInto(accounts *map[string]string, extra *map[string][]string, channel, account string) {
	ch := NormalizeChannelName(channel)
	acc := strings.TrimSpace(account)
	if ch == "" || acc == "" {
		return
	}
	if matchChannelAccount(*accounts, *extra, ch, acc) {
		return
	}
	if *accounts == nil {
		*accounts = make(map[string]string)
	}
	// If any equivalent key already occupies primary accounts, place into ExtraAccounts.
	hasPrimary := false
	for _, k := range channelAccountKeys(ch) {
		if strings.TrimSpace((*accounts)[k]) != "" {
			hasPrimary = true
			break
		}
	}
	if !hasPrimary {
		(*accounts)[ch] = acc
		return
	}
	if *extra == nil {
		*extra = make(map[string][]string)
	}
	(*extra)[ch] = append((*extra)[ch], acc)
}

func unbindAccountFrom(accounts *map[string]string, extra *map[string][]string, channel, account string) {
	ch := NormalizeChannelName(channel)
	acc := strings.TrimSpace(account)
	if ch == "" || acc == "" {
		return
	}
	keys := channelAccountKeys(ch)

	// Remove from extra accounts first
	if *extra != nil {
		for _, k := range keys {
			if list, ok := (*extra)[k]; ok {
				var kept []string
				for _, item := range list {
					if strings.TrimSpace(item) != acc {
						kept = append(kept, item)
					}
				}
				if len(kept) == 0 {
					delete(*extra, k)
				} else {
					(*extra)[k] = kept
				}
			}
		}
	}

	// Remove from primary accounts if matched
	if *accounts != nil {
		for _, k := range keys {
			if strings.TrimSpace((*accounts)[k]) == acc {
				delete(*accounts, k)
			}
		}
	}

	// Promote first remaining extra account into primary if primary is now empty
	hasPrimary := false
	if *accounts != nil {
		for _, k := range keys {
			if strings.TrimSpace((*accounts)[k]) != "" {
				hasPrimary = true
				break
			}
		}
	}
	if !hasPrimary && *extra != nil {
		for _, k := range keys {
			if list := (*extra)[k]; len(list) > 0 {
				promoted := strings.TrimSpace(list[0])
				if len(list) == 1 {
					delete(*extra, k)
				} else {
					(*extra)[k] = list[1:]
				}
				if promoted != "" {
					if *accounts == nil {
						*accounts = make(map[string]string)
					}
					(*accounts)[ch] = promoted
					break
				}
			}
		}
	}
	if *extra != nil && len(*extra) == 0 {
		*extra = nil
	}
}

// Person account binding helpers

func (p *Person) MatchAccount(channel, platformID string) bool {
	if p == nil {
		return false
	}
	return matchChannelAccount(p.Accounts, p.ExtraAccounts, channel, platformID)
}

func (p *Person) HasChannel(channel string) bool {
	return p.PrimaryAccount(channel) != ""
}

func (p *Person) PrimaryAccount(channel string) string {
	if p == nil {
		return ""
	}
	return primaryChannelAccount(p.Accounts, p.ExtraAccounts, channel)
}

func (p *Person) AllBindings() []AccountBinding {
	if p == nil {
		return nil
	}
	return collectAllBindings(p.Accounts, p.ExtraAccounts)
}

func (p *Person) BindAccount(channel, account string) {
	if p == nil {
		return
	}
	bindAccountInto(&p.Accounts, &p.ExtraAccounts, channel, account)
	p.Bindings = p.AllBindings()
}

func (p *Person) UnbindAccount(channel, account string) {
	if p == nil {
		return
	}
	unbindAccountFrom(&p.Accounts, &p.ExtraAccounts, channel, account)
	p.Bindings = p.AllBindings()
}

// Group account binding helpers

func (g *Group) MatchAccount(channel, platformID string) bool {
	if g == nil {
		return false
	}
	return matchChannelAccount(g.Accounts, g.ExtraAccounts, channel, platformID)
}

func (g *Group) HasChannel(channel string) bool {
	return g.PrimaryAccount(channel) != ""
}

func (g *Group) PrimaryAccount(channel string) string {
	if g == nil {
		return ""
	}
	return primaryChannelAccount(g.Accounts, g.ExtraAccounts, channel)
}

func (g *Group) AllBindings() []AccountBinding {
	if g == nil {
		return nil
	}
	return collectAllBindings(g.Accounts, g.ExtraAccounts)
}

func (g *Group) BindAccount(channel, account string) {
	if g == nil {
		return
	}
	bindAccountInto(&g.Accounts, &g.ExtraAccounts, channel, account)
	g.Bindings = g.AllBindings()
}

func (g *Group) UnbindAccount(channel, account string) {
	if g == nil {
		return
	}
	unbindAccountFrom(&g.Accounts, &g.ExtraAccounts, channel, account)
	g.Bindings = g.AllBindings()
}

// ResolvePerson finds a person by (channel, platformUserID).
// If not found, automatically creates data/people/stranger_<shortid>.md and returns created=true.
func (cm *ContactManager) ResolvePerson(channel, platformUserID, displayNameHint string) (*Person, bool, error) {
	channel = strings.TrimSpace(channel)
	platformUserID = strings.TrimSpace(platformUserID)
	if platformUserID == "" {
		return nil, false, fmt.Errorf("empty platform user id")
	}

	people, err := cm.ListPeople()
	if err != nil {
		return nil, false, err
	}
	for _, p := range people {
		if p.MatchAccount(channel, platformUserID) {
			return p, false, nil
		}
	}

	normCh := NormalizeChannelName(channel)
	if normCh == "" {
		normCh = channel
	}

	// Deterministic 6-char hex suffix for consistent mapping across restarts
	sum := sha256.Sum256([]byte(normCh + ":" + platformUserID))
	shortID := hex.EncodeToString(sum[:])[:6]
	personID := "stranger_" + shortID
	path := filepath.Join(cm.dataDir, "people", personID+".md")

	name := strings.TrimSpace(displayNameHint)
	if name == "" {
		name = "陌生人_" + shortID
	}

	p := &Person{
		PersonFrontmatter: PersonFrontmatter{
			ID:       personID,
			Name:     name,
			Relation: "刚认识的新朋友",
			Accounts: map[string]string{
				normCh: platformUserID,
			},
		},
		LongTermMemory: fmt.Sprintf("- 刚通过 %s 渠道初次见面，还在了解中。", normCh),
	}
	content, err := RenderPersonMarkdown(p)
	if err != nil {
		return nil, false, err
	}

	if err := atomicWriteFile(path, []byte(content)); err != nil {
		return nil, false, err
	}
	loaded, err := cm.loadPersonFile(path)
	if err != nil {
		return nil, false, err
	}
	return loaded, true, nil
}

// CreatePerson creates a new person card with structured fields and account bindings.
func (cm *ContactManager) CreatePerson(id, name, relation string, aliases []string, bindings []AccountBinding, ownerNotes string) (*Person, error) {
	safeID := sanitizeID(id)
	if safeID == "" {
		seed := fmt.Sprintf("%s:%d", strings.TrimSpace(name), time.Now().UnixNano())
		sum := sha256.Sum256([]byte(seed))
		safeID = "person_" + hex.EncodeToString(sum[:])[:6]
	}

	if _, err := cm.GetPerson(safeID); err == nil {
		return nil, fmt.Errorf("person %q already exists", safeID)
	}
	path := filepath.Join(cm.dataDir, "people", safeID+".md")
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("person %q already exists", safeID)
	}

	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = safeID
	}

	p := &Person{
		PersonFrontmatter: PersonFrontmatter{
			ID:       safeID,
			Name:     cleanName,
			Aliases:  dedupeStrings(aliases, cleanName),
			Relation: strings.TrimSpace(relation),
			Accounts: make(map[string]string),
		},
		OwnerNotes: strings.TrimSpace(normalizeLF(ownerNotes)),
	}
	for _, b := range bindings {
		p.BindAccount(b.Channel, b.Account)
	}

	content, err := RenderPersonMarkdown(p)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(path, []byte(content)); err != nil {
		return nil, err
	}
	cm.mu.Lock()
	delete(cm.personCache, path)
	cm.mu.Unlock()
	return cm.loadPersonFile(path)
}

// UpdatePersonProfile applies a structured partial update to an existing person card.
func (cm *ContactManager) UpdatePersonProfile(id string, u PersonProfileUpdate) (*Person, error) {
	p, err := cm.GetPerson(id)
	if err != nil {
		return nil, err
	}

	if u.Name != nil {
		if trimmed := strings.TrimSpace(*u.Name); trimmed != "" {
			p.Name = trimmed
		}
	}
	if u.Aliases != nil {
		p.Aliases = dedupeStrings(*u.Aliases, p.Name)
	}
	if u.Relation != nil {
		p.Relation = strings.TrimSpace(*u.Relation)
	}
	if u.Bindings != nil {
		p.Accounts = make(map[string]string)
		p.ExtraAccounts = nil
		for _, b := range *u.Bindings {
			p.BindAccount(b.Channel, b.Account)
		}
		p.Bindings = p.AllBindings()
	}
	if u.OwnerNotes != nil {
		p.OwnerNotes = strings.TrimSpace(normalizeLF(*u.OwnerNotes))
	}
	if u.LongTermMemory != nil {
		p.LongTermMemory = strings.TrimSpace(normalizeLF(*u.LongTermMemory))
	}
	if u.ReplaceChannelMemories {
		p.ChannelMemories = make(map[string]string)
		for k, v := range u.ChannelMemories {
			scope := strings.TrimSpace(k)
			body := strings.TrimSpace(normalizeLF(v))
			if scope != "" && body != "" {
				p.ChannelMemories[scope] = body
			}
		}
		if len(p.ChannelMemories) == 0 {
			p.ChannelMemories = nil
		}
	} else if u.ChannelMemories != nil {
		if p.ChannelMemories == nil {
			p.ChannelMemories = make(map[string]string)
		}
		for k, v := range u.ChannelMemories {
			scope := strings.TrimSpace(k)
			if scope == "" {
				continue
			}
			body := strings.TrimSpace(normalizeLF(v))
			if body == "" {
				delete(p.ChannelMemories, scope)
			} else {
				p.ChannelMemories[scope] = body
			}
		}
		if len(p.ChannelMemories) == 0 {
			p.ChannelMemories = nil
		}
	}

	content, err := RenderPersonMarkdown(p)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(p.FilePath, []byte(content)); err != nil {
		return nil, err
	}
	cm.mu.Lock()
	delete(cm.personCache, p.FilePath)
	cm.mu.Unlock()
	return cm.loadPersonFile(p.FilePath)
}

// UpdatePersonIdentityByBot ONLY updates Name (if non-empty) and appends unique Aliases,
// strictly preserving OwnerNotes, Relation, Accounts, ExtraAccounts, and all memories untouched.
func (cm *ContactManager) UpdatePersonIdentityByBot(id string, newName string, addAliases []string) (*Person, error) {
	p, err := cm.GetPerson(id)
	if err != nil {
		return nil, err
	}
	rawBytes, err := os.ReadFile(p.FilePath)
	if err != nil {
		return nil, err
	}
	norm := normalizeLF(string(rawBytes))
	_, body := splitFrontmatter(norm)

	fm := p.PersonFrontmatter
	changed := false
	if trimmed := strings.TrimSpace(newName); trimmed != "" && trimmed != fm.Name {
		fm.Name = trimmed
		changed = true
	}
	for _, a := range addAliases {
		a = strings.TrimSpace(a)
		if a == "" || a == fm.Name {
			continue
		}
		if !containsString(fm.Aliases, a) {
			fm.Aliases = append(fm.Aliases, a)
			changed = true
		}
	}
	if !changed {
		return p, nil
	}

	if len(fm.Accounts) == 0 {
		fm.Accounts = nil
	}
	if len(fm.ExtraAccounts) == 0 {
		fm.ExtraAccounts = nil
	}
	fmBytes, err := yaml.Marshal(&fm)
	if err != nil {
		return nil, err
	}

	updated := fmt.Sprintf("---\n%s---\n%s", string(fmBytes), body)
	if !strings.HasSuffix(updated, "\n") {
		updated += "\n"
	}
	if err := atomicWriteFile(p.FilePath, []byte(updated)); err != nil {
		return nil, err
	}
	cm.mu.Lock()
	delete(cm.personCache, p.FilePath)
	cm.mu.Unlock()
	return cm.loadPersonFile(p.FilePath)
}

// DeletePerson permanently removes a person's markdown card and evicts it from cache.
func (cm *ContactManager) DeletePerson(id string) error {
	p, err := cm.GetPerson(id)
	if err != nil {
		return err
	}
	if err := os.Remove(p.FilePath); err != nil && !os.IsNotExist(err) {
		return err
	}
	cm.mu.Lock()
	delete(cm.personCache, p.FilePath)
	cm.mu.Unlock()
	return nil
}

// MergePeople irreversibly merges sourceID into targetID:
// - merges all account bindings (putting same-channel extras into ExtraAccounts)
// - merges aliases & source display name
// - merges owner notes, overall memory, and per-channel memories
// - merges dm_<sourceID>.jsonl into dm_<targetID>.jsonl chronologically & cleans cursors.yaml
// - permanently deletes sourceID's markdown card
func (cm *ContactManager) MergePeople(targetID, sourceID string) (*Person, error) {
	targetID = strings.TrimSpace(targetID)
	sourceID = strings.TrimSpace(sourceID)
	if targetID == "" || sourceID == "" {
		return nil, fmt.Errorf("target_id and source_id are required")
	}
	if targetID == sourceID {
		return nil, fmt.Errorf("cannot merge person %q into itself", targetID)
	}

	target, err := cm.GetPerson(targetID)
	if err != nil {
		return nil, fmt.Errorf("load target person: %w", err)
	}
	source, err := cm.GetPerson(sourceID)
	if err != nil {
		return nil, fmt.Errorf("load source person: %w", err)
	}

	// 1. Merge bindings
	for _, b := range source.AllBindings() {
		target.BindAccount(b.Channel, b.Account)
	}

	// 2. Merge aliases + non-placeholder source name
	for _, a := range source.Aliases {
		a = strings.TrimSpace(a)
		if a != "" && a != target.Name && !containsString(target.Aliases, a) {
			target.Aliases = append(target.Aliases, a)
		}
	}
	if srcName := strings.TrimSpace(source.Name); srcName != "" && srcName != target.Name && !strings.HasPrefix(srcName, "陌生人_") {
		if !containsString(target.Aliases, srcName) {
			target.Aliases = append(target.Aliases, srcName)
		}
	}

	// 3. Merge OwnerNotes, LongTermMemory, and ChannelMemories
	target.OwnerNotes = mergeTextBlocks(target.OwnerNotes, source.OwnerNotes)
	target.LongTermMemory = mergeTextBlocks(target.LongTermMemory, source.LongTermMemory)
	if len(source.ChannelMemories) > 0 {
		if target.ChannelMemories == nil {
			target.ChannelMemories = make(map[string]string)
		}
		for scope, mem := range source.ChannelMemories {
			target.ChannelMemories[scope] = mergeTextBlocks(target.ChannelMemories[scope], mem)
		}
	}

	// 4. Save merged target atomically
	content, err := RenderPersonMarkdown(target)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(target.FilePath, []byte(content)); err != nil {
		return nil, err
	}
	cm.mu.Lock()
	delete(cm.personCache, target.FilePath)
	cm.mu.Unlock()

	// 5. Merge DM JSONL logs chronologically & remove source log
	sourceConvKey := "dm:" + source.ID
	targetConvKey := "dm:" + target.ID
	if err := cm.mergeDMLogs(targetConvKey, sourceConvKey, target.ID, source.ID); err != nil {
		return nil, fmt.Errorf("merge dm logs: %w", err)
	}

	// 6. Clean up source cursor from cursors.yaml
	if err := cm.deleteCursor(sourceConvKey); err != nil {
		return nil, fmt.Errorf("cleanup source cursor: %w", err)
	}

	// 7. Permanently delete source person card
	if err := os.Remove(source.FilePath); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("delete source person file: %w", err)
	}
	cm.mu.Lock()
	delete(cm.personCache, source.FilePath)
	cm.mu.Unlock()

	return cm.loadPersonFile(target.FilePath)
}

func (cm *ContactManager) mergeDMLogs(targetConvKey, sourceConvKey, targetID, sourceID string) error {
	cm.logMu.Lock()
	defer cm.logMu.Unlock()

	sourcePath := cm.logFilePath(sourceConvKey)
	if _, err := os.Stat(sourcePath); os.IsNotExist(err) {
		return nil
	}

	readJSONL := func(path string) ([]Message, error) {
		f, err := os.Open(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
		defer f.Close()
		var msgs []Message
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var m Message
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				continue
			}
			msgs = append(msgs, m)
		}
		return msgs, sc.Err()
	}

	targetPath := cm.logFilePath(targetConvKey)
	targetMsgs, err := readJSONL(targetPath)
	if err != nil {
		return err
	}
	sourceMsgs, err := readJSONL(sourcePath)
	if err != nil {
		return err
	}

	for i := range sourceMsgs {
		sourceMsgs[i].ConvKey = targetConvKey
		if !sourceMsgs[i].IsSelf && sourceMsgs[i].SenderID == sourceID {
			sourceMsgs[i].SenderID = targetID
		}
	}

	combined := make([]Message, 0, len(targetMsgs)+len(sourceMsgs))
	combined = append(combined, targetMsgs...)
	combined = append(combined, sourceMsgs...)

	sort.SliceStable(combined, func(i, j int) bool {
		return combined[i].Timestamp.Before(combined[j].Timestamp)
	})

	var buf strings.Builder
	for _, m := range combined {
		b, err := json.Marshal(m)
		if err != nil {
			continue
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}

	if err := atomicWriteFile(targetPath, []byte(buf.String())); err != nil {
		return err
	}
	if err := os.Remove(sourcePath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (cm *ContactManager) deleteCursor(convKey string) error {
	cm.cursorMu.Lock()
	defer cm.cursorMu.Unlock()
	all, err := cm.loadCursorsLocked()
	if err != nil {
		return err
	}
	if _, exists := all[convKey]; !exists {
		return nil
	}
	delete(all, convKey)
	data, err := yaml.Marshal(all)
	if err != nil {
		return err
	}
	return atomicWriteFile(cm.cursorsPath(), data)
}

func (cm *ContactManager) ListGroups() ([]*Group, error) {
	dir := filepath.Join(cm.dataDir, "groups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var list []*Group
	seenPaths := make(map[string]struct{})
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		seenPaths[path] = struct{}{}
		g, err := cm.loadGroupFile(path)
		if err != nil {
			continue
		}
		list = append(list, g)
	}

	cm.mu.Lock()
	for path := range cm.groupCache {
		if _, ok := seenPaths[path]; !ok {
			delete(cm.groupCache, path)
		}
	}
	cm.mu.Unlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list, nil
}

func (cm *ContactManager) loadGroupFile(path string) (*Group, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	cm.mu.RLock()
	if cached, ok := cm.groupCache[path]; ok && cached.ModTime.Equal(info.ModTime()) {
		cp := cloneGroup(cached)
		cm.mu.RUnlock()
		return cp, nil
	}
	cm.mu.RUnlock()

	rawBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	g, err := ParseGroupMarkdown(string(rawBytes), path, info.ModTime())
	if err != nil {
		return nil, err
	}

	cm.mu.Lock()
	cm.groupCache[path] = cloneGroup(g)
	cm.mu.Unlock()
	return g, nil
}

func (cm *ContactManager) GetGroup(id string) (*Group, error) {
	groups, err := cm.ListGroups()
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		if g.ID == id {
			return g, nil
		}
	}
	return nil, fmt.Errorf("group %q not found", id)
}

func (cm *ContactManager) SaveRawGroup(id string, content string) error {
	var targetPath string
	if g, err := cm.GetGroup(id); err == nil {
		targetPath = g.FilePath
	} else {
		safeID := sanitizeID(id)
		if safeID == "" {
			return fmt.Errorf("invalid group id")
		}
		targetPath = filepath.Join(cm.dataDir, "groups", safeID+".md")
	}
	if err := atomicWriteFile(targetPath, []byte(normalizeLF(content))); err != nil {
		return err
	}
	cm.mu.Lock()
	delete(cm.groupCache, targetPath)
	cm.mu.Unlock()
	return nil
}

func (cm *ContactManager) ResolveGroup(channel, platformGroupID, nameHint string) (*Group, bool, error) {
	channel = strings.TrimSpace(channel)
	platformGroupID = strings.TrimSpace(platformGroupID)
	if platformGroupID == "" {
		return nil, false, fmt.Errorf("empty platform group id")
	}
	groups, err := cm.ListGroups()
	if err != nil {
		return nil, false, err
	}
	for _, g := range groups {
		if g.MatchAccount(channel, platformGroupID) {
			return g, false, nil
		}
		if g.ID == platformGroupID {
			return g, false, nil
		}
	}

	normCh := NormalizeChannelName(channel)
	if normCh == "" {
		normCh = channel
	}

	sum := sha256.Sum256([]byte(normCh + ":" + platformGroupID))
	shortID := hex.EncodeToString(sum[:])[:6]
	groupID := "group_" + shortID
	path := filepath.Join(cm.dataDir, "groups", groupID+".md")

	name := strings.TrimSpace(nameHint)
	if name == "" {
		name = "新群聊_" + shortID
	}

	g := &Group{
		GroupFrontmatter: GroupFrontmatter{
			ID:   groupID,
			Name: name,
			Accounts: map[string]string{
				normCh: platformGroupID,
			},
		},
		GroupMemory: "- 刚加入的新群聊。",
	}
	content, err := RenderGroupMarkdown(g)
	if err != nil {
		return nil, false, err
	}
	if err := atomicWriteFile(path, []byte(content)); err != nil {
		return nil, false, err
	}
	loaded, err := cm.loadGroupFile(path)
	if err != nil {
		return nil, false, err
	}
	return loaded, true, nil
}

// CreateGroup creates a new group card with structured fields and account bindings.
func (cm *ContactManager) CreateGroup(id, name string, bindings []AccountBinding, ownerNotes string) (*Group, error) {
	safeID := sanitizeID(id)
	if safeID == "" {
		seed := fmt.Sprintf("%s:%d", strings.TrimSpace(name), time.Now().UnixNano())
		sum := sha256.Sum256([]byte(seed))
		safeID = "group_" + hex.EncodeToString(sum[:])[:6]
	}

	if _, err := cm.GetGroup(safeID); err == nil {
		return nil, fmt.Errorf("group %q already exists", safeID)
	}
	path := filepath.Join(cm.dataDir, "groups", safeID+".md")
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("group %q already exists", safeID)
	}

	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = safeID
	}

	g := &Group{
		GroupFrontmatter: GroupFrontmatter{
			ID:       safeID,
			Name:     cleanName,
			Accounts: make(map[string]string),
		},
		OwnerNotes: strings.TrimSpace(normalizeLF(ownerNotes)),
	}
	for _, b := range bindings {
		g.BindAccount(b.Channel, b.Account)
	}

	content, err := RenderGroupMarkdown(g)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(path, []byte(content)); err != nil {
		return nil, err
	}
	cm.mu.Lock()
	delete(cm.groupCache, path)
	cm.mu.Unlock()
	return cm.loadGroupFile(path)
}

// UpdateGroupProfile applies a structured partial update to an existing group card.
func (cm *ContactManager) UpdateGroupProfile(id string, u GroupProfileUpdate) (*Group, error) {
	g, err := cm.GetGroup(id)
	if err != nil {
		return nil, err
	}

	if u.Name != nil {
		if trimmed := strings.TrimSpace(*u.Name); trimmed != "" {
			g.Name = trimmed
		}
	}
	if u.Bindings != nil {
		g.Accounts = make(map[string]string)
		g.ExtraAccounts = nil
		for _, b := range *u.Bindings {
			g.BindAccount(b.Channel, b.Account)
		}
		g.Bindings = g.AllBindings()
	}
	if u.OwnerNotes != nil {
		g.OwnerNotes = strings.TrimSpace(normalizeLF(*u.OwnerNotes))
	}
	if u.GroupMemory != nil {
		g.GroupMemory = strings.TrimSpace(normalizeLF(*u.GroupMemory))
	}

	content, err := RenderGroupMarkdown(g)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(g.FilePath, []byte(content)); err != nil {
		return nil, err
	}
	cm.mu.Lock()
	delete(cm.groupCache, g.FilePath)
	cm.mu.Unlock()
	return cm.loadGroupFile(g.FilePath)
}

// DeleteGroup permanently removes a group's markdown card and evicts it from cache.
func (cm *ContactManager) DeleteGroup(id string) error {
	g, err := cm.GetGroup(id)
	if err != nil {
		return err
	}
	if err := os.Remove(g.FilePath); err != nil && !os.IsNotExist(err) {
		return err
	}
	cm.mu.Lock()
	delete(cm.groupCache, g.FilePath)
	cm.mu.Unlock()
	return nil
}

// UpdatePersonMemory atomically replaces ONLY the `## 总体记忆` (or legacy `## 长期记忆`) AI section,
// strictly preserving YAML frontmatter, `## 统筹者备注`, `## 渠道记忆`, and any other human sections.
func (cm *ContactManager) UpdatePersonMemory(personID string, newMemoryBody string) (string, error) {
	p, err := cm.GetPerson(personID)
	if err != nil {
		return "", err
	}
	rawBytes, err := os.ReadFile(p.FilePath)
	if err != nil {
		return "", err
	}
	rawStr := string(rawBytes)
	targetHeading := PersonOverallMemoryHeading
	if !hasMarkdownHeading(rawStr, PersonOverallMemoryHeading) && hasMarkdownHeading(rawStr, PersonMemoryHeading) {
		targetHeading = PersonMemoryHeading
	}
	updated := ReplaceMarkdownSection(
		rawStr,
		targetHeading,
		personMemoryComment,
		newMemoryBody,
	)
	if err := atomicWriteFile(p.FilePath, []byte(updated)); err != nil {
		return "", err
	}
	cm.mu.Lock()
	delete(cm.personCache, p.FilePath)
	cm.mu.Unlock()
	return p.FilePath, nil
}

// UpdatePersonChannelMemory atomically replaces ONLY the `### <scope>` subsection inside `## 渠道记忆`
// (creating `## 渠道记忆` if missing), strictly preserving YAML frontmatter, `## 统筹者备注`,
// `## 总体记忆`/`## 长期记忆`, and all other `### <other_scope>` entries.
func (cm *ContactManager) UpdatePersonChannelMemory(personID string, scope string, newBody string) (string, error) {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return "", fmt.Errorf("empty channel memory scope")
	}
	p, err := cm.GetPerson(personID)
	if err != nil {
		return "", err
	}
	rawBytes, err := os.ReadFile(p.FilePath)
	if err != nil {
		return "", err
	}
	updated := ReplaceMarkdownSubsection(
		string(rawBytes),
		PersonChannelMemoryHeading,
		personChannelMemoryComment,
		scope,
		newBody,
	)
	if err := atomicWriteFile(p.FilePath, []byte(updated)); err != nil {
		return "", err
	}
	cm.mu.Lock()
	delete(cm.personCache, p.FilePath)
	cm.mu.Unlock()
	return p.FilePath, nil
}

// UpdateGroupMemory atomically replaces ONLY the `## 群记忆与共同梗` AI section,
// strictly preserving YAML frontmatter, `## 群规与统筹者备注`, and any other human sections.
func (cm *ContactManager) UpdateGroupMemory(groupID string, newMemoryBody string) (string, error) {
	g, err := cm.GetGroup(groupID)
	if err != nil {
		return "", err
	}
	rawBytes, err := os.ReadFile(g.FilePath)
	if err != nil {
		return "", err
	}
	updated := ReplaceMarkdownSection(
		string(rawBytes),
		GroupMemoryHeading,
		groupMemoryComment,
		newMemoryBody,
	)
	if err := atomicWriteFile(g.FilePath, []byte(updated)); err != nil {
		return "", err
	}
	cm.mu.Lock()
	delete(cm.groupCache, g.FilePath)
	cm.mu.Unlock()
	return g.FilePath, nil
}

// Conversation JSONL log methods

func (cm *ContactManager) logFilePath(convKey string) string {
	return filepath.Join(cm.dataDir, "logs", SafeConvFilename(convKey)+".jsonl")
}

func (cm *ContactManager) AppendLog(convKey string, msg Message) (int, error) {
	cm.logMu.Lock()
	defer cm.logMu.Unlock()

	path := cm.logFilePath(convKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}

	lineCount := 0
	if existing, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(existing)
		sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) != "" {
				lineCount++
			}
		}
		existing.Close()
	}

	b, err := json.Marshal(msg)
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return 0, err
	}
	return lineCount + 1, nil
}

func (cm *ContactManager) ReadRecentLogs(convKey string, limit int) ([]Message, error) {
	msgs, _, err := cm.ReadLogsAfter(convKey, 0)
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(msgs) > limit {
		return msgs[len(msgs)-limit:], nil
	}
	return msgs, nil
}

// ChannelsSeenInLog returns deduplicated, normalized channel names ("webui" -> "webchat")
// that have appeared in recent logs for convKey.
func (cm *ContactManager) ChannelsSeenInLog(convKey string) []string {
	msgs, err := cm.ReadRecentLogs(convKey, 500)
	if err != nil || len(msgs) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, m := range msgs {
		ch := NormalizeChannelName(m.Channel)
		if ch == "" {
			continue
		}
		if _, ok := seen[ch]; !ok {
			seen[ch] = struct{}{}
			out = append(out, ch)
		}
	}
	sort.Strings(out)
	return out
}

func (cm *ContactManager) ReadLogsAfter(convKey string, afterLine int) ([]Message, int, error) {
	cm.logMu.Lock()
	defer cm.logMu.Unlock()

	path := cm.logFilePath(convKey)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer f.Close()

	var result []Message
	lineNo := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		lineNo++
		if lineNo <= afterLine {
			continue
		}
		var m Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		result = append(result, m)
	}
	if err := sc.Err(); err != nil {
		return nil, lineNo, err
	}
	return result, lineNo, nil
}

// Cursors (data/logs/cursors.yaml)

func (cm *ContactManager) cursorsPath() string {
	return filepath.Join(cm.dataDir, "logs", "cursors.yaml")
}

func (cm *ContactManager) AllCursors() (map[string]CursorEntry, error) {
	cm.cursorMu.Lock()
	defer cm.cursorMu.Unlock()
	return cm.loadCursorsLocked()
}

func (cm *ContactManager) GetCursor(convKey string) (CursorEntry, error) {
	cm.cursorMu.Lock()
	defer cm.cursorMu.Unlock()
	all, err := cm.loadCursorsLocked()
	if err != nil {
		return CursorEntry{}, err
	}
	return all[convKey], nil
}

func (cm *ContactManager) SetCursor(convKey string, entry CursorEntry) error {
	cm.cursorMu.Lock()
	defer cm.cursorMu.Unlock()
	all, err := cm.loadCursorsLocked()
	if err != nil {
		return err
	}
	all[convKey] = entry
	data, err := yaml.Marshal(all)
	if err != nil {
		return err
	}
	return atomicWriteFile(cm.cursorsPath(), data)
}

func (cm *ContactManager) loadCursorsLocked() (map[string]CursorEntry, error) {
	all := make(map[string]CursorEntry)
	data, err := os.ReadFile(cm.cursorsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return all, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return all, nil
	}
	if err := yaml.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	return all, nil
}

// Markdown frontmatter & section parsing helpers

func ParsePersonMarkdown(raw string, filePath string, modTime time.Time) (*Person, error) {
	norm := normalizeLF(raw)
	fmText, body := splitFrontmatter(norm)

	var fm PersonFrontmatter
	if strings.TrimSpace(fmText) != "" {
		if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
			return nil, fmt.Errorf("parse person frontmatter %s: %w", filePath, err)
		}
	}
	if fm.ID == "" && filePath != "" {
		fm.ID = strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	}
	if fm.Name == "" {
		fm.Name = fm.ID
	}
	if fm.Accounts == nil {
		fm.Accounts = make(map[string]string)
	}

	sections := parseMarkdownSections(body)
	var longTerm string
	if overall, ok := sections[PersonOverallMemoryHeading]; ok {
		longTerm = stripHTMLComments(overall)
	} else {
		longTerm = stripHTMLComments(sections[PersonMemoryHeading])
	}

	p := &Person{
		PersonFrontmatter: fm,
		OwnerNotes:        stripHTMLComments(sections[PersonOwnerHeading]),
		LongTermMemory:    longTerm,
		ChannelMemories:   parseMarkdownSubsections(sections[PersonChannelMemoryHeading]),
		FilePath:          filePath,
		RawContent:        norm,
		ModTime:           modTime,
	}
	p.Bindings = p.AllBindings()
	return p, nil
}

func ParseGroupMarkdown(raw string, filePath string, modTime time.Time) (*Group, error) {
	norm := normalizeLF(raw)
	fmText, body := splitFrontmatter(norm)

	var fm GroupFrontmatter
	if strings.TrimSpace(fmText) != "" {
		if err := yaml.Unmarshal([]byte(fmText), &fm); err != nil {
			return nil, fmt.Errorf("parse group frontmatter %s: %w", filePath, err)
		}
	}
	if fm.ID == "" && filePath != "" {
		fm.ID = strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	}
	if fm.Name == "" {
		fm.Name = fm.ID
	}
	if fm.Accounts == nil {
		fm.Accounts = make(map[string]string)
	}

	sections := parseMarkdownSections(body)
	g := &Group{
		GroupFrontmatter: fm,
		OwnerNotes:       stripHTMLComments(sections[GroupOwnerHeading]),
		GroupMemory:      stripHTMLComments(sections[GroupMemoryHeading]),
		FilePath:         filePath,
		RawContent:       norm,
		ModTime:          modTime,
	}
	g.Bindings = g.AllBindings()
	return g, nil
}

// RenderPersonMarkdown renders a Person into canonical YAML frontmatter + tiered markdown sections
// (`## 统筹者备注`, `## 总体记忆`, and `## 渠道记忆` with sorted `### <scope>` subsections).
func RenderPersonMarkdown(p *Person) (string, error) {
	if p == nil {
		return "", fmt.Errorf("nil person")
	}
	fm := p.PersonFrontmatter
	if len(fm.Accounts) == 0 {
		fm.Accounts = nil
	}
	if len(fm.ExtraAccounts) == 0 {
		fm.ExtraAccounts = nil
	}
	fmBytes, err := yaml.Marshal(&fm)
	if err != nil {
		return "", fmt.Errorf("marshal person frontmatter: %w", err)
	}

	var b strings.Builder
	b.WriteString("---\n")
	b.Write(fmBytes)
	b.WriteString("---\n\n")

	b.WriteString(PersonOwnerHeading)
	b.WriteString("\n")
	b.WriteString(personOwnerComment)
	b.WriteString("\n")
	if notes := strings.TrimSpace(normalizeLF(p.OwnerNotes)); notes != "" {
		b.WriteString(notes)
		b.WriteString("\n")
	}
	b.WriteString("\n")

	b.WriteString(PersonOverallMemoryHeading)
	b.WriteString("\n")
	b.WriteString(personMemoryComment)
	b.WriteString("\n")
	if mem := strings.TrimSpace(normalizeLF(p.LongTermMemory)); mem != "" {
		b.WriteString(mem)
		b.WriteString("\n")
	}
	b.WriteString("\n")

	b.WriteString(PersonChannelMemoryHeading)
	b.WriteString("\n")
	b.WriteString(personChannelMemoryComment)
	b.WriteString("\n")
	if len(p.ChannelMemories) > 0 {
		scopes := make([]string, 0, len(p.ChannelMemories))
		for k, v := range p.ChannelMemories {
			if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
				scopes = append(scopes, k)
			}
		}
		sort.Strings(scopes)
		for _, scope := range scopes {
			b.WriteString("\n### ")
			b.WriteString(strings.TrimSpace(scope))
			b.WriteString("\n")
			b.WriteString(strings.TrimSpace(normalizeLF(p.ChannelMemories[scope])))
			b.WriteString("\n")
		}
	}

	return b.String(), nil
}

// RenderGroupMarkdown renders a Group into canonical YAML frontmatter + markdown sections.
func RenderGroupMarkdown(g *Group) (string, error) {
	if g == nil {
		return "", fmt.Errorf("nil group")
	}
	fm := g.GroupFrontmatter
	if len(fm.Accounts) == 0 {
		fm.Accounts = nil
	}
	if len(fm.ExtraAccounts) == 0 {
		fm.ExtraAccounts = nil
	}
	fmBytes, err := yaml.Marshal(&fm)
	if err != nil {
		return "", fmt.Errorf("marshal group frontmatter: %w", err)
	}

	var b strings.Builder
	b.WriteString("---\n")
	b.Write(fmBytes)
	b.WriteString("---\n\n")

	b.WriteString(GroupOwnerHeading)
	b.WriteString("\n")
	b.WriteString(groupOwnerComment)
	b.WriteString("\n")
	if notes := strings.TrimSpace(normalizeLF(g.OwnerNotes)); notes != "" {
		b.WriteString(notes)
		b.WriteString("\n")
	}
	b.WriteString("\n")

	b.WriteString(GroupMemoryHeading)
	b.WriteString("\n")
	b.WriteString(groupMemoryComment)
	b.WriteString("\n")
	if mem := strings.TrimSpace(normalizeLF(g.GroupMemory)); mem != "" {
		b.WriteString(mem)
		b.WriteString("\n")
	}
	return b.String(), nil
}

func splitFrontmatter(s string) (string, string) {
	if !strings.HasPrefix(s, "---\n") {
		return "", s
	}
	rest := s[4:]
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		return rest[:idx], rest[idx+5:]
	}
	if strings.HasSuffix(rest, "\n---") {
		return rest[:len(rest)-4], ""
	}
	return "", s
}

func hasMarkdownHeading(raw string, heading string) bool {
	norm := normalizeLF(raw)
	_, body := splitFrontmatter(norm)
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == heading {
			return true
		}
	}
	return false
}

func parseMarkdownSections(body string) map[string]string {
	sections := make(map[string]string)
	lines := strings.Split(body, "\n")
	var currentHeading string
	var buf []string
	flush := func() {
		if currentHeading != "" {
			sections[currentHeading] = strings.TrimSpace(strings.Join(buf, "\n"))
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			flush()
			currentHeading = trimmed
			buf = nil
			continue
		}
		if currentHeading != "" {
			buf = append(buf, line)
		}
	}
	flush()
	return sections
}

func parseMarkdownSubsections(sectionBody string) map[string]string {
	if strings.TrimSpace(sectionBody) == "" {
		return nil
	}
	subs := make(map[string]string)
	lines := strings.Split(normalizeLF(sectionBody), "\n")
	var currentKey string
	var buf []string
	flush := func() {
		if currentKey != "" {
			if val := stripHTMLComments(strings.Join(buf, "\n")); val != "" {
				subs[currentKey] = val
			}
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			flush()
			currentKey = strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
			buf = nil
			continue
		}
		if currentKey != "" {
			buf = append(buf, line)
		}
	}
	flush()
	if len(subs) == 0 {
		return nil
	}
	return subs
}

// ReplaceMarkdownSection replaces ONLY the body of the specified `## ` heading,
// strictly preserving frontmatter, all other sections, and any HTML comment directly under the heading.
func ReplaceMarkdownSection(raw string, heading string, defaultComment string, newBody string) string {
	norm := normalizeLF(raw)
	lines := strings.Split(norm, "\n")

	startIdx := -1
	endIdx := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if startIdx == -1 {
			if trimmed == heading {
				startIdx = i
			}
		} else if strings.HasPrefix(trimmed, "## ") {
			endIdx = i
			break
		}
	}

	cleanedNew := strings.TrimSpace(normalizeLF(newBody))

	if startIdx == -1 {
		base := strings.TrimRight(norm, "\n")
		var b strings.Builder
		b.WriteString(base)
		b.WriteString("\n\n")
		b.WriteString(heading)
		b.WriteString("\n")
		if defaultComment != "" {
			b.WriteString(defaultComment)
			b.WriteString("\n")
		}
		if cleanedNew != "" {
			b.WriteString(cleanedNew)
			b.WriteString("\n")
		}
		return b.String()
	}

	// Preserve leading HTML comment(s) immediately under the heading
	preservedComments := []string{}
	cursor := startIdx + 1
	for cursor < endIdx {
		trimmed := strings.TrimSpace(lines[cursor])
		if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
			preservedComments = append(preservedComments, lines[cursor])
			cursor++
			continue
		}
		break
	}
	if len(preservedComments) == 0 && defaultComment != "" {
		preservedComments = append(preservedComments, defaultComment)
	}

	var out []string
	out = append(out, lines[:startIdx+1]...)
	out = append(out, preservedComments...)
	if cleanedNew != "" {
		out = append(out, strings.Split(cleanedNew, "\n")...)
	}
	if endIdx < len(lines) {
		out = append(out, "")
		out = append(out, lines[endIdx:]...)
	}

	result := strings.Join(out, "\n")
	if !strings.HasSuffix(result, "\n") {
		result += "\n"
	}
	return result
}

// ReplaceMarkdownSubsection atomically updates ONLY `### <subHeadingKey>` inside `sectionHeading` (a `## ` section),
// strictly preserving frontmatter, all other `## ` sections, and all sibling `### ` subsections.
func ReplaceMarkdownSubsection(raw string, sectionHeading string, defaultComment string, subHeadingKey string, newBody string) string {
	norm := normalizeLF(raw)
	lines := strings.Split(norm, "\n")

	secStart := -1
	secEnd := len(lines)
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if secStart == -1 {
			if trimmed == sectionHeading {
				secStart = i
			}
		} else if strings.HasPrefix(trimmed, "## ") {
			secEnd = i
			break
		}
	}

	subKey := strings.TrimSpace(subHeadingKey)
	cleanedNew := strings.TrimSpace(normalizeLF(newBody))

	if secStart == -1 {
		if cleanedNew == "" {
			if !strings.HasSuffix(norm, "\n") {
				return norm + "\n"
			}
			return norm
		}
		base := strings.TrimRight(norm, "\n")
		var b strings.Builder
		b.WriteString(base)
		b.WriteString("\n\n")
		b.WriteString(sectionHeading)
		b.WriteString("\n")
		if defaultComment != "" {
			b.WriteString(defaultComment)
			b.WriteString("\n")
		}
		b.WriteString("\n### ")
		b.WriteString(subKey)
		b.WriteString("\n")
		b.WriteString(cleanedNew)
		b.WriteString("\n")
		return b.String()
	}

	type subBlock struct {
		key   string
		lines []string
	}

	var preamble []string
	var blocks []subBlock
	var current *subBlock

	secLines := lines[secStart+1 : secEnd]
	for _, line := range secLines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "### ") {
			k := strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
			blocks = append(blocks, subBlock{key: k})
			current = &blocks[len(blocks)-1]
			continue
		}
		if current == nil {
			preamble = append(preamble, line)
		} else {
			current.lines = append(current.lines, line)
		}
	}

	// Trim trailing blank lines from preamble & each existing block
	trimTrailingEmpty := func(ls []string) []string {
		for len(ls) > 0 && strings.TrimSpace(ls[len(ls)-1]) == "" {
			ls = ls[:len(ls)-1]
		}
		return ls
	}
	preamble = trimTrailingEmpty(preamble)
	if len(preamble) == 0 && defaultComment != "" {
		preamble = []string{defaultComment}
	}

	found := false
	updatedBlocks := make([]subBlock, 0, len(blocks)+1)
	for _, blk := range blocks {
		if blk.key == subKey {
			found = true
			if cleanedNew != "" {
				updatedBlocks = append(updatedBlocks, subBlock{
					key:   subKey,
					lines: strings.Split(cleanedNew, "\n"),
				})
			}
			continue
		}
		blk.lines = trimTrailingEmpty(blk.lines)
		updatedBlocks = append(updatedBlocks, blk)
	}
	if !found && cleanedNew != "" {
		updatedBlocks = append(updatedBlocks, subBlock{
			key:   subKey,
			lines: strings.Split(cleanedNew, "\n"),
		})
	}

	var out []string
	out = append(out, lines[:secStart+1]...)
	out = append(out, preamble...)
	for _, blk := range updatedBlocks {
		out = append(out, "")
		out = append(out, "### "+blk.key)
		out = append(out, blk.lines...)
	}
	if secEnd < len(lines) {
		out = append(out, "")
		out = append(out, lines[secEnd:]...)
	}

	result := strings.Join(out, "\n")
	if !strings.HasSuffix(result, "\n") {
		result += "\n"
	}
	return result
}

func mergeTextBlocks(base, addition string) string {
	b := strings.TrimSpace(normalizeLF(base))
	a := strings.TrimSpace(normalizeLF(addition))
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	if b == a || strings.Contains(b, a) {
		return b
	}
	seen := make(map[string]struct{})
	for _, line := range strings.Split(b, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			seen[t] = struct{}{}
		}
	}
	var extra []string
	for _, line := range strings.Split(a, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; !dup {
			seen[t] = struct{}{}
			extra = append(extra, line)
		}
	}
	if len(extra) == 0 {
		return b
	}
	return b + "\n" + strings.Join(extra, "\n")
}

func dedupeStrings(items []string, exclude string) []string {
	var out []string
	seen := make(map[string]struct{})
	ex := strings.TrimSpace(exclude)
	for _, item := range items {
		s := strings.TrimSpace(item)
		if s == "" || s == ex {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if strings.TrimSpace(item) == target {
			return true
		}
	}
	return false
}

func stripHTMLComments(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "<!--") && strings.HasSuffix(trimmed, "-->") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".momo-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

func clonePerson(p *Person) *Person {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Aliases != nil {
		cp.Aliases = append([]string(nil), p.Aliases...)
	}
	if p.Accounts != nil {
		cp.Accounts = make(map[string]string, len(p.Accounts))
		for k, v := range p.Accounts {
			cp.Accounts[k] = v
		}
	}
	if p.ExtraAccounts != nil {
		cp.ExtraAccounts = make(map[string][]string, len(p.ExtraAccounts))
		for k, v := range p.ExtraAccounts {
			cp.ExtraAccounts[k] = append([]string(nil), v...)
		}
	}
	if p.Bindings != nil {
		cp.Bindings = append([]AccountBinding(nil), p.Bindings...)
	}
	if p.ChannelMemories != nil {
		cp.ChannelMemories = make(map[string]string, len(p.ChannelMemories))
		for k, v := range p.ChannelMemories {
			cp.ChannelMemories[k] = v
		}
	}
	return &cp
}

func cloneGroup(g *Group) *Group {
	if g == nil {
		return nil
	}
	cp := *g
	if g.Accounts != nil {
		cp.Accounts = make(map[string]string, len(g.Accounts))
		for k, v := range g.Accounts {
			cp.Accounts[k] = v
		}
	}
	if g.ExtraAccounts != nil {
		cp.ExtraAccounts = make(map[string][]string, len(g.ExtraAccounts))
		for k, v := range g.ExtraAccounts {
			cp.ExtraAccounts[k] = append([]string(nil), v...)
		}
	}
	if g.Bindings != nil {
		cp.Bindings = append([]AccountBinding(nil), g.Bindings...)
	}
	return &cp
}
