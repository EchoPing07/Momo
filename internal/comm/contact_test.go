package comm

import (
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
