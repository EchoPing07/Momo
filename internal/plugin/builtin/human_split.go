package builtin

import (
	"context"
	"strings"
	"unicode/utf8"

	"momo/internal/comm"
	"momo/internal/config"
	"momo/internal/plugin"
)

type HumanSplitPlugin struct {
	plugin.BasePlugin
	cfgMgr *config.Manager
}

func NewHumanSplitPlugin(cfgMgr *config.Manager) *HumanSplitPlugin {
	return &HumanSplitPlugin{cfgMgr: cfgMgr}
}

func (p *HumanSplitPlugin) currentCfg() config.HumanSplitConfig {
	if p.cfgMgr == nil {
		return config.HumanSplitConfig{Enabled: true, MinDelayMs: 400, MaxDelayMs: 1500}
	}
	return p.cfgMgr.Get().Plugins.Builtin.HumanSplit
}

func (p *HumanSplitPlugin) Name() string        { return "human_split" }
func (p *HumanSplitPlugin) Version() string     { return "0.2.0" }
func (p *HumanSplitPlugin) Description() string { return "短句拆分与拟人化打字停顿" }
func (p *HumanSplitPlugin) Kind() string        { return "builtin" }
func (p *HumanSplitPlugin) Hooks() []plugin.HookName {
	return []plugin.HookName{plugin.HookBeforeSend}
}
func (p *HumanSplitPlugin) Tools() []plugin.ToolSpec { return nil }
func (p *HumanSplitPlugin) Enabled() bool            { return p.currentCfg().Enabled }
func (p *HumanSplitPlugin) Status() string {
	if p.Enabled() {
		return "running"
	}
	return "disabled"
}

func (p *HumanSplitPlugin) ConfigSnapshot() map[string]any {
	c := p.currentCfg()
	return map[string]any{
		"enabled":      c.Enabled,
		"min_delay_ms": c.MinDelayMs,
		"max_delay_ms": c.MaxDelayMs,
	}
}

func (p *HumanSplitPlugin) BeforeSend(_ context.Context, in plugin.BeforeSendInput) (plugin.BeforeSendResult, error) {
	if len(in.Bubbles) > 1 {
		return plugin.BeforeSendResult{Bubbles: in.Bubbles}, nil
	}
	raw := strings.TrimSpace(in.Text)
	if raw == "" && len(in.Bubbles) == 1 {
		raw = strings.TrimSpace(in.Bubbles[0].Text)
	}
	if raw == "" {
		return plugin.BeforeSendResult{Bubbles: in.Bubbles}, nil
	}

	cfg := p.currentCfg()
	parts := SplitNaturalMessages(raw)
	minDelay := cfg.MinDelayMs
	maxDelay := cfg.MaxDelayMs
	if minDelay <= 0 {
		minDelay = 400
	}
	if maxDelay < minDelay {
		maxDelay = 1500
	}

	bubbles := make([]comm.OutgoingBubble, 0, len(parts))
	for i, part := range parts {
		runes := utf8.RuneCountInString(part)
		delay := minDelay + runes*45
		if i == 0 {
			delay = minDelay / 2
			if delay < 150 {
				delay = 150
			}
		} else {
			if delay < minDelay {
				delay = minDelay
			}
			if delay > maxDelay {
				delay = maxDelay
			}
		}
		bubbles = append(bubbles, comm.OutgoingBubble{
			Text:    part,
			DelayMs: delay,
		})
	}
	return plugin.BeforeSendResult{Bubbles: bubbles}, nil
}

// SplitNaturalMessages splits a reply into concise human-like chat bubbles.
func SplitNaturalMessages(text string) []string {
	text = strings.ReplaceAll(strings.TrimSpace(text), "\r\n", "\n")
	if text == "" {
		return nil
	}

	var segments []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) <= 18 {
			segments = append(segments, line)
			continue
		}
		segments = append(segments, splitByPunctuation(line)...)
	}

	var merged []string
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if len(merged) > 0 && utf8.RuneCountInString(seg) <= 3 && !strings.ContainsAny(seg, "？?！!") {
			merged[len(merged)-1] = merged[len(merged)-1] + " " + seg
			continue
		}
		merged = append(merged, seg)
	}

	if len(merged) > 5 {
		merged[4] = strings.Join(merged[4:], "\n")
		merged = merged[:5]
	}

	if len(merged) == 0 {
		return []string{text}
	}
	return merged
}

func splitByPunctuation(line string) []string {
	runes := []rune(line)
	var out []string
	var cur []rune
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		cur = append(cur, r)
		if isSentenceBreak(r) {
			for i+1 < len(runes) && isTrailingPunct(runes[i+1]) {
				i++
				cur = append(cur, runes[i])
			}
			if len(cur) >= 6 {
				out = append(out, strings.TrimSpace(string(cur)))
				cur = nil
			}
		}
	}
	if len(cur) > 0 {
		rem := strings.TrimSpace(string(cur))
		if rem != "" {
			out = append(out, rem)
		}
	}
	return out
}

func isSentenceBreak(r rune) bool {
	switch r {
	case '。', '！', '？', '!', '?', '～', '~', '…':
		return true
	default:
		return false
	}
}

func isTrailingPunct(r rune) bool {
	switch r {
	case '。', '！', '？', '!', '?', '～', '~', '…', '.', '”', '"', '）', ')':
		return true
	default:
		return false
	}
}
