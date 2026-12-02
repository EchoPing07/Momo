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
	PersonOwnerHeading  = "## 统筹者备注"
	PersonMemoryHeading = "## 长期记忆"
	GroupOwnerHeading   = "## 群规与统筹者备注"
	GroupMemoryHeading  = "## 群记忆与共同梗"
)

type PersonFrontmatter struct {
	ID       string            `yaml:"id" json:"id"`
	Name     string            `yaml:"name" json:"name"`
	Aliases  []string          `yaml:"aliases,omitempty" json:"aliases,omitempty"`
	Relation string            `yaml:"relation,omitempty" json:"relation,omitempty"`
	Accounts map[string]string `yaml:"accounts,omitempty" json:"accounts,omitempty"`
}

type Person struct {
	PersonFrontmatter `yaml:",inline"`
	OwnerNotes        string    `json:"owner_notes"`
	LongTermMemory    string    `json:"long_term_memory"`
	FilePath          string    `json:"file_path"`
	RawContent        string    `json:"raw_content,omitempty"`
	ModTime           time.Time `json:"mod_time"`
}

type GroupFrontmatter struct {
	ID       string            `yaml:"id" json:"id"`
	Name     string            `yaml:"name" json:"name"`
	Accounts map[string]string `yaml:"accounts,omitempty" json:"accounts,omitempty"`
}

type Group struct {
	GroupFrontmatter `yaml:",inline"`
	OwnerNotes       string    `json:"owner_notes"`
	GroupMemory      string    `json:"group_memory"`
	FilePath         string    `json:"file_path"`
	RawContent       string    `json:"raw_content,omitempty"`
	ModTime          time.Time `json:"mod_time"`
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

func channelAccountKeys(channel string) []string {
	switch channel {
	case "webchat":
		return []string{"webchat", "webui"}
	case "webui":
		return []string{"webui", "webchat"}
	default:
		return []string{channel}
	}
}

func matchChannelAccount(accounts map[string]string, channel, platformID string) bool {
	for _, k := range channelAccountKeys(channel) {
		if acc, ok := accounts[k]; ok && acc == platformID {
			return true
		}
	}
	return false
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
		if matchChannelAccount(p.Accounts, channel, platformUserID) {
			return p, false, nil
		}
	}

	// Deterministic 6-char hex suffix for consistent mapping across restarts
	sum := sha256.Sum256([]byte(channel + ":" + platformUserID))
	shortID := hex.EncodeToString(sum[:])[:6]
	personID := "stranger_" + shortID
	path := filepath.Join(cm.dataDir, "people", personID+".md")

	name := strings.TrimSpace(displayNameHint)
	if name == "" {
		name = "陌生人_" + shortID
	}

	fm := PersonFrontmatter{
		ID:       personID,
		Name:     name,
		Relation: "刚认识的新朋友",
		Accounts: map[string]string{
			channel: platformUserID,
		},
	}
	fmBytes, err := yaml.Marshal(&fm)
	if err != nil {
		return nil, false, err
	}

	content := fmt.Sprintf("---\n%s---\n\n%s\n<!-- 只读区：仅人工编辑，AI 与长记忆层严禁修改 -->\n\n%s\n<!-- AI 维护区：由长记忆层在做梦模式中自动更新与精简 -->\n- 刚通过 %s 渠道初次见面，还在了解中。\n",
		string(fmBytes), PersonOwnerHeading, PersonMemoryHeading, channel)

	if err := atomicWriteFile(path, []byte(content)); err != nil {
		return nil, false, err
	}
	p, err := cm.loadPersonFile(path)
	if err != nil {
		return nil, false, err
	}
	return p, true, nil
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
		if matchChannelAccount(g.Accounts, channel, platformGroupID) {
			return g, false, nil
		}
		if g.ID == platformGroupID {
			return g, false, nil
		}
	}

	sum := sha256.Sum256([]byte(channel + ":" + platformGroupID))
	shortID := hex.EncodeToString(sum[:])[:6]
	groupID := "group_" + shortID
	path := filepath.Join(cm.dataDir, "groups", groupID+".md")

	name := strings.TrimSpace(nameHint)
	if name == "" {
		name = "新群聊_" + shortID
	}

	fm := GroupFrontmatter{
		ID:   groupID,
		Name: name,
		Accounts: map[string]string{
			channel: platformGroupID,
		},
	}
	fmBytes, err := yaml.Marshal(&fm)
	if err != nil {
		return nil, false, err
	}
	content := fmt.Sprintf("---\n%s---\n\n%s\n<!-- 只读区：仅人工编辑 -->\n\n%s\n<!-- AI 维护区：由长记忆层自动维护 -->\n- 刚加入的新群聊。\n",
		string(fmBytes), GroupOwnerHeading, GroupMemoryHeading)
	if err := atomicWriteFile(path, []byte(content)); err != nil {
		return nil, false, err
	}
	g, err := cm.loadGroupFile(path)
	if err != nil {
		return nil, false, err
	}
	return g, true, nil
}

// UpdatePersonMemory atomically replaces ONLY the `## 长期记忆` AI section,
// strictly preserving YAML frontmatter, `## 统筹者备注`, and any other human sections.
func (cm *ContactManager) UpdatePersonMemory(personID string, newMemoryBody string) (string, error) {
	p, err := cm.GetPerson(personID)
	if err != nil {
		return "", err
	}
	rawBytes, err := os.ReadFile(p.FilePath)
	if err != nil {
		return "", err
	}
	updated := ReplaceMarkdownSection(
		string(rawBytes),
		PersonMemoryHeading,
		"<!-- AI 维护区：由长记忆层在做梦模式中自动更新与精简 -->",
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
		"<!-- AI 维护区：由长记忆层自动维护 -->",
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
	return &Person{
		PersonFrontmatter: fm,
		OwnerNotes:        stripHTMLComments(sections[PersonOwnerHeading]),
		LongTermMemory:    stripHTMLComments(sections[PersonMemoryHeading]),
		FilePath:          filePath,
		RawContent:        norm,
		ModTime:           modTime,
	}, nil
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
	return &Group{
		GroupFrontmatter: fm,
		OwnerNotes:       stripHTMLComments(sections[GroupOwnerHeading]),
		GroupMemory:      stripHTMLComments(sections[GroupMemoryHeading]),
		FilePath:         filePath,
		RawContent:       norm,
		ModTime:          modTime,
	}, nil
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
	return &cp
}
