package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"momo/internal/config"
	"momo/internal/plugin"
)

func TestHumanSplitNaturalMessages(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("plugins:\n  builtin:\n    human_split:\n      enabled: true\n      min_delay_ms: 400\n      max_delay_ms: 1200\n"), 0o644)
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	p := NewHumanSplitPlugin(cfgMgr)

	resShort, err := p.BeforeSend(context.Background(), plugin.BeforeSendInput{
		Text: "行啊没问题哈哈",
	})
	if err != nil {
		t.Fatalf("BeforeSend short: %v", err)
	}
	if len(resShort.Bubbles) != 1 || resShort.Bubbles[0].Text != "行啊没问题哈哈" {
		t.Fatalf("expected 1 bubble for short text, got %+v", resShort.Bubbles)
	}

	longText := "行啊周六下午见！这次你可别再鸽大家了哈哈。对了，你上次落我这儿的护膝记得拿回去呀？"
	resLong, err := p.BeforeSend(context.Background(), plugin.BeforeSendInput{
		Text: longText,
	})
	if err != nil {
		t.Fatalf("BeforeSend long: %v", err)
	}
	if len(resLong.Bubbles) != 3 {
		t.Fatalf("expected 3 bubbles, got %d: %+v", len(resLong.Bubbles), resLong.Bubbles)
	}
	for i, b := range resLong.Bubbles {
		if i > 0 && (b.DelayMs < 400 || b.DelayMs > 1200) {
			t.Fatalf("bubble %d delay %d out of bounds [400,1200]", i, b.DelayMs)
		}
	}
}
