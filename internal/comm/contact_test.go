package comm

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestContactManagerSeedAndAtomicAISectionUpdate(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewContactManager(dir)
	if err != nil {
		t.Fatalf("NewContactManager: %v", err)
	}

	// Verify seed files exist and parse cleanly
	selfProf, err := cm.GetSelf()
	if err != nil || !strings.Contains(selfProf.Content, "毛毛") {
		t.Fatalf("expected seeded self.md, got err=%v content=%q", err, selfProf)
	}

	zs, err := cm.GetPerson("zhangsan")
	if err != nil {
		t.Fatalf("GetPerson zhangsan: %v", err)
	}
	if zs.Name != "张三" || zs.Accounts["webui"] != "user_zhangsan" {
		t.Fatalf("unexpected zhangsan frontmatter: %+v", zs)
	}
	if !strings.Contains(zs.OwnerNotes, "说话爱反讽") {
		t.Fatalf("unexpected OwnerNotes: %q", zs.OwnerNotes)
	}

	// Atomically update ONLY the AI memory section
	newMem := "- 2026-12：刚拿到 Go 后端 offer，非常开心。\n- 约好周六下午一起打篮球。"
	if _, err := cm.UpdatePersonMemory("zhangsan", newMem); err != nil {
		t.Fatalf("UpdatePersonMemory: %v", err)
	}

	rawAfter, err := os.ReadFile(zs.FilePath)
	if err != nil {
		t.Fatalf("read updated file: %v", err)
	}
	text := string(rawAfter)

	// Frontmatter and human-maintained section must be strictly preserved
	if !strings.Contains(text, "webui: \"user_zhangsan\"") {
		t.Fatalf("frontmatter account lost:\n%s", text)
	}
	if !strings.Contains(text, "## 统筹者备注\n<!-- 只读区：仅人工编辑，AI 与长记忆层严禁修改 -->\n说话爱反讽，喜欢开玩笑，别把他的吐槽当真。") {
		t.Fatalf("owner notes section modified:\n%s", text)
	}
	if !strings.Contains(text, "<!-- AI 维护区：由长记忆层在做梦模式中自动更新与精简 -->") {
		t.Fatalf("AI comment marker lost:\n%s", text)
	}
	if !strings.Contains(text, "刚拿到 Go 后端 offer") {
		t.Fatalf("new memory missing:\n%s", text)
	}
	if strings.Contains(text, "喜欢轻松互损") {
		t.Fatalf("old AI memory should have been replaced:\n%s", text)
	}

	// Verify group AI-section-only update too
	if _, err := cm.UpdateGroupMemory("dorm_404", "- 周六下午全员去东操场打球。"); err != nil {
		t.Fatalf("UpdateGroupMemory: %v", err)
	}
	g, err := cm.GetGroup("dorm_404")
	if err != nil {
		t.Fatalf("GetGroup: %v", err)
	}
	if !strings.Contains(g.OwnerNotes, "不要在群里泄露私聊秘密") {
		t.Fatalf("group owner notes lost: %q", g.OwnerNotes)
	}
	if !strings.Contains(g.GroupMemory, "东操场打球") {
		t.Fatalf("group memory not updated: %q", g.GroupMemory)
	}
}

func TestStrangerAutoCreateAndHotReload(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewContactManager(dir)
	if err != nil {
		t.Fatalf("NewContactManager: %v", err)
	}

	p1, created1, err := cm.ResolvePerson("webui", "unknown_acc_42", "阿明")
	if err != nil {
		t.Fatalf("ResolvePerson: %v", err)
	}
	if !created1 || !strings.HasPrefix(p1.ID, "stranger_") || p1.Name != "阿明" {
		t.Fatalf("expected new stranger card, got created=%v person=%+v", created1, p1)
	}

	// Second lookup returns existing person without recreating
	p2, created2, err := cm.ResolvePerson("webui", "unknown_acc_42", "ignored")
	if err != nil {
		t.Fatalf("ResolvePerson second: %v", err)
	}
	if created2 || p2.ID != p1.ID {
		t.Fatalf("expected existing stranger %s, got created=%v id=%s", p1.ID, created2, p2.ID)
	}

	// Manual edit on disk should hot-reload immediately (bump mtime to avoid coarse FS timestamp)
	edited := strings.Replace(p1.RawContent, "刚认识的新朋友", "新来的后端同事", 1)
	if err := os.WriteFile(p1.FilePath, []byte(edited), 0o644); err != nil {
		t.Fatalf("manual edit: %v", err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(p1.FilePath, future, future)

	p3, err := cm.GetPerson(p1.ID)
	if err != nil {
		t.Fatalf("GetPerson after edit: %v", err)
	}
	if p3.Relation != "新来的后端同事" {
		t.Fatalf("expected hot-reloaded relation, got %q", p3.Relation)
	}
}

func TestLogsAndCursors(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewContactManager(dir)
	if err != nil {
		t.Fatalf("NewContactManager: %v", err)
	}

	for i := 1; i <= 4; i++ {
		line, err := cm.AppendLog("dm:zhangsan", Message{
			ID:        "m" + string(rune('0'+i)),
			Channel:   "webui",
			ConvKey:   "dm:zhangsan",
			SenderID:  "zhangsan",
			Segments:  []Segment{{Type: SegText, Text: "hello"}},
			Timestamp: time.Now(),
		})
		if err != nil || line != i {
			t.Fatalf("AppendLog %d: line=%d err=%v", i, line, err)
		}
	}

	if err := cm.SetCursor("dm:zhangsan", CursorEntry{LastLine: 2, LastSummary: "ok"}); err != nil {
		t.Fatalf("SetCursor: %v", err)
	}
	cur, err := cm.GetCursor("dm:zhangsan")
	if err != nil || cur.LastLine != 2 {
		t.Fatalf("GetCursor: %+v err=%v", cur, err)
	}

	delta, latest, err := cm.ReadLogsAfter("dm:zhangsan", cur.LastLine)
	if err != nil || latest != 4 || len(delta) != 2 {
		t.Fatalf("ReadLogsAfter: len=%d latest=%d err=%v", len(delta), latest, err)
	}
}

func TestTieredMemoryParsingAndAtomicUpdates(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewContactManager(dir)
	if err != nil {
		t.Fatalf("NewContactManager: %v", err)
	}

	// Verify FormatMemoryScope normalization
	if got := FormatMemoryScope("webui", "dm:zhangsan"); got != "webchat:dm" {
		t.Fatalf("FormatMemoryScope(webui, dm): got %q", got)
	}
	if got := FormatMemoryScope("qq", "group:dorm_404"); got != "qq:group:dorm_404" {
		t.Fatalf("FormatMemoryScope(qq, group): got %q", got)
	}

	// 1. Legacy file (zhangsan.md uses `## 长期记忆`): add channel memories without touching owner notes or frontmatter
	if _, err := cm.UpdatePersonChannelMemory("zhangsan", "qq:dm", "- 在 QQ 上聊过新买的球鞋。"); err != nil {
		t.Fatalf("UpdatePersonChannelMemory qq:dm: %v", err)
	}
	if _, err := cm.UpdatePersonChannelMemory("zhangsan", "webchat:dm", "- 在网页测试了图片发送功能。"); err != nil {
		t.Fatalf("UpdatePersonChannelMemory webchat:dm: %v", err)
	}
	// Replace only qq:dm, keeping webchat:dm untouched
	if _, err := cm.UpdatePersonChannelMemory("zhangsan", "qq:dm", "- QQ 约好周日打球。"); err != nil {
		t.Fatalf("UpdatePersonChannelMemory qq:dm update: %v", err)
	}

	zs, err := cm.GetPerson("zhangsan")
	if err != nil {
		t.Fatalf("GetPerson zhangsan: %v", err)
	}
	if !strings.Contains(zs.OwnerNotes, "说话爱反讽") {
		t.Fatalf("owner notes modified: %q", zs.OwnerNotes)
	}
	if !strings.Contains(zs.LongTermMemory, "打篮球") {
		t.Fatalf("legacy long term memory lost: %q", zs.LongTermMemory)
	}
	if zs.ChannelMemories["qq:dm"] != "- QQ 约好周日打球。" {
		t.Fatalf("qq:dm mismatch: %+v", zs.ChannelMemories)
	}
	if zs.ChannelMemories["webchat:dm"] != "- 在网页测试了图片发送功能。" {
		t.Fatalf("webchat:dm mismatch: %+v", zs.ChannelMemories)
	}
	if !strings.Contains(zs.RawContent, "webui: \"user_zhangsan\"") {
		t.Fatalf("legacy frontmatter should remain intact:\n%s", zs.RawContent)
	}

	// 2. Modern tiered file (## 总体记忆 + ## 渠道记忆): UpdatePersonMemory must preserve OwnerNotes & ChannelMemories
	p, err := cm.CreatePerson("lisi", "李四", "同事", []string{"四哥"}, []AccountBinding{
		{Channel: "webchat", Account: "user_lisi"},
		{Channel: "qq", Account: "QQ_LISI_1"},
	}, "工作认真，不喜欢晚间打扰。")
	if err != nil {
		t.Fatalf("CreatePerson lisi: %v", err)
	}
	if _, err := cm.UpdatePersonChannelMemory("lisi", "qq:group:dorm_404", "- 在群里发过表情包。"); err != nil {
		t.Fatalf("UpdatePersonChannelMemory lisi: %v", err)
	}
	if _, err := cm.UpdatePersonMemory("lisi", "- 擅长 Go 与分布式系统。"); err != nil {
		t.Fatalf("UpdatePersonMemory lisi: %v", err)
	}

	reloaded, err := cm.GetPerson("lisi")
	if err != nil {
		t.Fatalf("GetPerson lisi: %v", err)
	}
	if reloaded.OwnerNotes != p.OwnerNotes {
		t.Fatalf("owner notes changed: got %q want %q", reloaded.OwnerNotes, p.OwnerNotes)
	}
	if reloaded.LongTermMemory != "- 擅长 Go 与分布式系统。" {
		t.Fatalf("overall memory mismatch: %q", reloaded.LongTermMemory)
	}
	if reloaded.ChannelMemories["qq:group:dorm_404"] != "- 在群里发过表情包。" {
		t.Fatalf("channel memory lost after overall update: %+v", reloaded.ChannelMemories)
	}
	if !strings.Contains(reloaded.RawContent, PersonOverallMemoryHeading) || !strings.Contains(reloaded.RawContent, PersonChannelMemoryHeading) {
		t.Fatalf("expected tiered headings in file:\n%s", reloaded.RawContent)
	}

	// Clearing a single channel scope removes only that scope
	if _, err := cm.UpdatePersonChannelMemory("lisi", "qq:group:dorm_404", ""); err != nil {
		t.Fatalf("clear channel memory: %v", err)
	}
	afterClear, err := cm.GetPerson("lisi")
	if err != nil {
		t.Fatalf("GetPerson after clear: %v", err)
	}
	if len(afterClear.ChannelMemories) != 0 {
		t.Fatalf("expected empty channel memories after clearing, got %+v", afterClear.ChannelMemories)
	}
}

func TestStructuredCRUDAndBotIdentityUpdate(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewContactManager(dir)
	if err != nil {
		t.Fatalf("NewContactManager: %v", err)
	}

	// CreatePerson with explicit ID + duplicate error + auto ID
	p, err := cm.CreatePerson("wangwu", "王五", "邻居", []string{"小王"}, []AccountBinding{
		{Channel: "webui", Account: "wc_ww"},
		{Channel: "qq", Account: "qq_ww_1"},
		{Channel: "qq", Account: "qq_ww_2"},
	}, "养了一只柴犬。")
	if err != nil {
		t.Fatalf("CreatePerson wangwu: %v", err)
	}
	if !p.MatchAccount("webchat", "wc_ww") || !p.MatchAccount("webui", "wc_ww") {
		t.Fatalf("expected webchat/webui equivalence on MatchAccount")
	}
	if !p.MatchAccount("qq", "qq_ww_1") || !p.MatchAccount("qq", "qq_ww_2") {
		t.Fatalf("expected both primary and extra qq accounts to match: %+v", p)
	}
	if p.PrimaryAccount("qq") != "qq_ww_1" || !p.HasChannel("qq") {
		t.Fatalf("PrimaryAccount(qq) unexpected: %q", p.PrimaryAccount("qq"))
	}
	if len(p.Bindings) != 3 {
		t.Fatalf("expected 3 normalized bindings, got %+v", p.Bindings)
	}

	// Unbind primary promotes extra account
	p.UnbindAccount("qq", "qq_ww_1")
	if p.PrimaryAccount("qq") != "qq_ww_2" || p.MatchAccount("qq", "qq_ww_1") {
		t.Fatalf("expected qq_ww_2 promoted after unbinding qq_ww_1: %+v", p)
	}

	// Duplicate CreatePerson must fail
	if _, err := cm.CreatePerson("wangwu", "重复", "", nil, nil, ""); err == nil {
		t.Fatalf("expected duplicate CreatePerson error")
	}
	// Auto-generated ID when id is empty
	autoP, err := cm.CreatePerson("", "无ID好友", "", nil, nil, "")
	if err != nil || !strings.HasPrefix(autoP.ID, "person_") {
		t.Fatalf("expected auto-generated person id, got p=%+v err=%v", autoP, err)
	}

	// UpdatePersonProfile partial update
	newRel := "好哥们"
	newMem := "- 喜欢喝美式咖啡。"
	updated, err := cm.UpdatePersonProfile("wangwu", PersonProfileUpdate{
		Relation:        &newRel,
		LongTermMemory:  &newMem,
		ChannelMemories: map[string]string{"webchat:dm": "- 刚分享了柴犬照片。"},
	})
	if err != nil {
		t.Fatalf("UpdatePersonProfile: %v", err)
	}
	if updated.Relation != "好哥们" || updated.OwnerNotes != "养了一只柴犬。" || updated.LongTermMemory != newMem {
		t.Fatalf("unexpected UpdatePersonProfile result: %+v", updated)
	}
	if updated.ChannelMemories["webchat:dm"] != "- 刚分享了柴犬照片。" {
		t.Fatalf("channel memory missing after profile update: %+v", updated.ChannelMemories)
	}

	// UpdatePersonIdentityByBot MUST ONLY update Name & append unique Aliases, strictly preserving everything else
	botUpdated, err := cm.UpdatePersonIdentityByBot("wangwu", "王大锤", []string{"小王", "大锤", "王大锤"})
	if err != nil {
		t.Fatalf("UpdatePersonIdentityByBot: %v", err)
	}
	if botUpdated.Name != "王大锤" {
		t.Fatalf("expected updated name 王大锤, got %q", botUpdated.Name)
	}
	if len(botUpdated.Aliases) != 2 || botUpdated.Aliases[0] != "小王" || botUpdated.Aliases[1] != "大锤" {
		t.Fatalf("expected deduped aliases [小王 大锤], got %+v", botUpdated.Aliases)
	}
	if botUpdated.Relation != "好哥们" || botUpdated.OwnerNotes != "养了一只柴犬。" || botUpdated.LongTermMemory != newMem {
		t.Fatalf("UpdatePersonIdentityByBot must preserve relation/notes/memory: %+v", botUpdated)
	}
	if !botUpdated.MatchAccount("qq", "qq_ww_2") || botUpdated.ChannelMemories["webchat:dm"] != "- 刚分享了柴犬照片。" {
		t.Fatalf("UpdatePersonIdentityByBot must preserve accounts & channel memories: %+v", botUpdated)
	}

	// DeletePerson
	if err := cm.DeletePerson(autoP.ID); err != nil {
		t.Fatalf("DeletePerson: %v", err)
	}
	if _, err := cm.GetPerson(autoP.ID); err == nil {
		t.Fatalf("expected deleted person not found")
	}

	// Group CRUD: CreateGroup, UpdateGroupProfile, DeleteGroup
	g, err := cm.CreateGroup("dev_team", "开发组", []AccountBinding{
		{Channel: "qq", Account: "GRP_DEV_1"},
	}, "群内禁发广告。")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if !g.MatchAccount("qq", "GRP_DEV_1") || g.OwnerNotes != "群内禁发广告。" {
		t.Fatalf("unexpected created group: %+v", g)
	}

	gNewName := "核心开发组"
	gNewMem := "- 每周五下午做代码评审。"
	gNewBindings := []AccountBinding{
		{Channel: "qq", Account: "GRP_DEV_1"},
		{Channel: "webchat", Account: "web_dev"},
	}
	gUpd, err := cm.UpdateGroupProfile("dev_team", GroupProfileUpdate{
		Name:        &gNewName,
		Bindings:    &gNewBindings,
		GroupMemory: &gNewMem,
	})
	if err != nil {
		t.Fatalf("UpdateGroupProfile: %v", err)
	}
	if gUpd.Name != "核心开发组" || !gUpd.MatchAccount("webchat", "web_dev") || gUpd.GroupMemory != gNewMem || gUpd.OwnerNotes != "群内禁发广告。" {
		t.Fatalf("unexpected UpdateGroupProfile result: %+v", gUpd)
	}

	if err := cm.DeleteGroup("dev_team"); err != nil {
		t.Fatalf("DeleteGroup: %v", err)
	}
	if _, err := cm.GetGroup("dev_team"); err == nil {
		t.Fatalf("expected deleted group not found")
	}
}

func TestMergePeopleIrreversible(t *testing.T) {
	dir := t.TempDir()
	cm, err := NewContactManager(dir)
	if err != nil {
		t.Fatalf("NewContactManager: %v", err)
	}

	// Create target (has webchat + qq_1) and source (has qq_2 + alias + notes + memories + logs)
	target, err := cm.CreatePerson("alice", "爱丽丝", "好友", []string{"小爱"}, []AccountBinding{
		{Channel: "webchat", Account: "wc_alice"},
		{Channel: "qq", Account: "qq_alice_primary"},
	}, "爱吃抹茶。")
	if err != nil {
		t.Fatalf("CreatePerson alice: %v", err)
	}
	if _, err := cm.UpdatePersonMemory("alice", "- 喜欢看科幻电影。"); err != nil {
		t.Fatal(err)
	}
	if _, err := cm.UpdatePersonChannelMemory("alice", "webchat:dm", "- 在网页讨论过三体。"); err != nil {
		t.Fatal(err)
	}

	source, err := cm.CreatePerson("stranger_abc123", "Alice_QQ", "刚认识", []string{"莉丝", "小爱"}, []AccountBinding{
		{Channel: "qq", Account: "qq_alice_alt"},
		{Channel: "telegram", Account: "tg_alice"},
	}, "周末常去图书馆。")
	if err != nil {
		t.Fatalf("CreatePerson source: %v", err)
	}
	if _, err := cm.UpdatePersonMemory("stranger_abc123", "- 喜欢看科幻电影。\n- 养了一只蓝猫。"); err != nil {
		t.Fatal(err)
	}
	if _, err := cm.UpdatePersonChannelMemory("stranger_abc123", "qq:dm", "- 在 QQ 聊过猫粮推荐。"); err != nil {
		t.Fatal(err)
	}

	// Add interleaved DM logs for target and source + cursor for source
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 1, 10, 10, 0, 0, time.UTC)
	t4 := time.Date(2026, 12, 1, 10, 15, 0, 0, time.UTC)

	_, _ = cm.AppendLog("dm:alice", Message{ID: "m1", Channel: "webui", ConvKey: "dm:alice", SenderID: "alice", Segments: []Segment{{Type: SegText, Text: "hi web"}}, Timestamp: t1})
	_, _ = cm.AppendLog("dm:stranger_abc123", Message{ID: "m2", Channel: "qq", ConvKey: "dm:stranger_abc123", SenderID: "stranger_abc123", Segments: []Segment{{Type: SegText, Text: "hi qq"}}, Timestamp: t2})
	_, _ = cm.AppendLog("dm:stranger_abc123", Message{ID: "m3", Channel: "qq", ConvKey: "dm:stranger_abc123", SenderID: "self", IsSelf: true, Segments: []Segment{{Type: SegText, Text: "bot reply"}}, Timestamp: t3})
	_, _ = cm.AppendLog("dm:alice", Message{ID: "m4", Channel: "webchat", ConvKey: "dm:alice", SenderID: "alice", Segments: []Segment{{Type: SegText, Text: "back on web"}}, Timestamp: t4})

	if err := cm.SetCursor("dm:stranger_abc123", CursorEntry{LastLine: 2}); err != nil {
		t.Fatal(err)
	}

	// Self-merge must fail
	if _, err := cm.MergePeople("alice", "alice"); err == nil {
		t.Fatalf("expected error on self-merge")
	}

	merged, err := cm.MergePeople(target.ID, source.ID)
	if err != nil {
		t.Fatalf("MergePeople: %v", err)
	}

	// 1. Source card permanently deleted
	if _, err := os.Stat(source.FilePath); !os.IsNotExist(err) {
		t.Fatalf("expected source file deleted, stat err=%v", err)
	}
	if _, err := cm.GetPerson(source.ID); err == nil {
		t.Fatalf("expected GetPerson(source) to fail after merge")
	}

	// 2. Bindings merged across different and same channels
	if !merged.MatchAccount("webchat", "wc_alice") ||
		!merged.MatchAccount("qq", "qq_alice_primary") ||
		!merged.MatchAccount("qq", "qq_alice_alt") ||
		!merged.MatchAccount("telegram", "tg_alice") {
		t.Fatalf("merged bindings incomplete: accounts=%+v extra=%+v bindings=%+v", merged.Accounts, merged.ExtraAccounts, merged.Bindings)
	}
	if merged.PrimaryAccount("qq") != "qq_alice_primary" {
		t.Fatalf("expected primary qq preserved, got %q", merged.PrimaryAccount("qq"))
	}
	if len(merged.ExtraAccounts["qq"]) != 1 || merged.ExtraAccounts["qq"][0] != "qq_alice_alt" {
		t.Fatalf("expected same-channel account placed in ExtraAccounts, got %+v", merged.ExtraAccounts)
	}

	// 3. Aliases include source aliases + source display name (deduped)
	for _, wantAlias := range []string{"小爱", "莉丝", "Alice_QQ"} {
		if !containsString(merged.Aliases, wantAlias) {
			t.Fatalf("expected alias %q in %+v", wantAlias, merged.Aliases)
		}
	}

	// 4. Notes & memories merged without duplicate lines
	if !strings.Contains(merged.OwnerNotes, "爱吃抹茶") || !strings.Contains(merged.OwnerNotes, "图书馆") {
		t.Fatalf("owner notes not merged: %q", merged.OwnerNotes)
	}
	if strings.Count(merged.LongTermMemory, "科幻电影") != 1 || !strings.Contains(merged.LongTermMemory, "蓝猫") {
		t.Fatalf("overall memory merge unexpected: %q", merged.LongTermMemory)
	}
	if merged.ChannelMemories["webchat:dm"] == "" || merged.ChannelMemories["qq:dm"] == "" {
		t.Fatalf("channel memories not merged: %+v", merged.ChannelMemories)
	}

	// 5. DM JSONL logs merged chronologically, conv_key & sender_id rewritten, source log removed
	if _, err := os.Stat(cm.logFilePath("dm:stranger_abc123")); !os.IsNotExist(err) {
		t.Fatalf("expected source dm log removed")
	}
	logs, err := cm.ReadRecentLogs("dm:alice", 10)
	if err != nil {
		t.Fatalf("ReadRecentLogs: %v", err)
	}
	if len(logs) != 4 {
		t.Fatalf("expected 4 merged messages, got %d", len(logs))
	}
	wantOrder := []string{"m1", "m2", "m3", "m4"}
	for i, wantID := range wantOrder {
		if logs[i].ID != wantID {
			t.Fatalf("chronological order mismatch at %d: got %s want %s", i, logs[i].ID, wantID)
		}
		if logs[i].ConvKey != "dm:alice" {
			t.Fatalf("conv_key not rewritten at %d: %q", i, logs[i].ConvKey)
		}
	}
	if logs[1].SenderID != "alice" {
		t.Fatalf("expected non-self sender_id rewritten to alice, got %q", logs[1].SenderID)
	}
	if !logs[2].IsSelf || logs[2].SenderID != "self" {
		t.Fatalf("expected self message sender_id preserved, got %+v", logs[2])
	}

	// 6. Cursor for source cleaned up
	cursors, err := cm.AllCursors()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := cursors["dm:stranger_abc123"]; exists {
		t.Fatalf("expected source cursor deleted from cursors.yaml")
	}

	// 7. ChannelsSeenInLog deduplicates and normalizes webui -> webchat
	seenCh := cm.ChannelsSeenInLog("dm:alice")
	if len(seenCh) != 2 || seenCh[0] != "qq" || seenCh[1] != "webchat" {
		t.Fatalf("ChannelsSeenInLog unexpected: %+v", seenCh)
	}
}

type stubWebInputChannel struct {
	name          string
	enabled       bool
	allowWebInput bool
	started       int
	stopped       int
}

func (s *stubWebInputChannel) Name() string { return s.name }
func (s *stubWebInputChannel) Info() ChannelInfo {
	return ChannelInfo{
		Name:    s.name,
		Enabled: s.enabled,
		UI: ChannelUISpec{
			ShowInChat:    true,
			AllowWebInput: s.allowWebInput,
		},
	}
}
func (s *stubWebInputChannel) Start(context.Context, InboundHandler) error { s.started++; return nil }
func (s *stubWebInputChannel) Send(context.Context, SendRequest) error     { return nil }
func (s *stubWebInputChannel) Stop(context.Context) error                  { s.stopped++; return nil }
func (s *stubWebInputChannel) SubmitWebInput(context.Context, WebInputRequest) (*WebInputResult, error) {
	return &WebInputResult{ConvKey: "dm:test"}, nil
}

func TestChannelRegistryWebInputAndRestart(t *testing.T) {
	reg := NewChannelRegistry()
	wc := &stubWebInputChannel{name: "webchat", enabled: true, allowWebInput: true}
	ro := &stubWebInputChannel{name: "readonly", enabled: true, allowWebInput: false}
	reg.Register(wc)
	reg.Register(ro)

	if got, ok := reg.GetWebInput("webchat"); !ok || got == nil {
		t.Fatalf("expected GetWebInput(webchat) to succeed")
	}
	if got, ok := reg.GetWebInput("webui"); !ok || got == nil {
		t.Fatalf("expected GetWebInput(webui) alias to succeed")
	}
	if _, ok := reg.GetWebInput("readonly"); ok {
		t.Fatalf("expected GetWebInput(readonly) to return false when UI.AllowWebInput is false")
	}

	if err := reg.RestartChannel(context.Background(), "webchat", nil); err != nil {
		t.Fatalf("RestartChannel enabled: %v", err)
	}
	if wc.stopped != 1 || wc.started != 1 {
		t.Fatalf("expected stop=1 start=1, got stop=%d start=%d", wc.stopped, wc.started)
	}

	wc.enabled = false
	if err := reg.RestartChannel(context.Background(), "webchat", nil); err != nil {
		t.Fatalf("RestartChannel disabled: %v", err)
	}
	if wc.stopped != 2 || wc.started != 1 {
		t.Fatalf("expected disabled channel to stay stopped: stop=%d start=%d", wc.stopped, wc.started)
	}
}
