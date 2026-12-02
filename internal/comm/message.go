package comm

import (
	"fmt"
	"strings"
	"time"
)

type SegmentType string

const (
	SegText    SegmentType = "text"
	SegImage   SegmentType = "image"
	SegSticker SegmentType = "sticker"
	SegVideo   SegmentType = "video"
	SegReply   SegmentType = "reply"
	SegMention SegmentType = "mention"
)

type Segment struct {
	Type SegmentType    `json:"type"`
	Text string         `json:"text,omitempty"`
	URL  string         `json:"url,omitempty"`
	Path string         `json:"path,omitempty"`
	Meta map[string]any `json:"meta,omitempty"`
}

type Message struct {
	ID          string         `json:"id"`
	Channel     string         `json:"channel"`
	ConvKey     string         `json:"conv_key"`
	SenderID    string         `json:"sender_id"`
	SenderName  string         `json:"sender_name,omitempty"`
	IsSelf      bool           `json:"is_self,omitempty"`
	GroupID     string         `json:"group_id,omitempty"`
	Segments    []Segment      `json:"segments"`
	Timestamp   time.Time      `json:"timestamp"`
	PlatformRaw map[string]any `json:"platform_raw,omitempty"`
}

type OutgoingBubble struct {
	Text        string    `json:"text,omitempty"`
	Segments    []Segment `json:"segments,omitempty"`
	StickerPath string    `json:"sticker_path,omitempty"`
	DelayMs     int       `json:"delay_ms,omitempty"`
}

func (b OutgoingBubble) NormalizedSegments() []Segment {
	if len(b.Segments) > 0 {
		out := make([]Segment, len(b.Segments))
		copy(out, b.Segments)
		return out
	}
	var segs []Segment
	if strings.TrimSpace(b.Text) != "" {
		segs = append(segs, Segment{Type: SegText, Text: b.Text})
	}
	if strings.TrimSpace(b.StickerPath) != "" {
		segs = append(segs, Segment{Type: SegSticker, Path: b.StickerPath})
	}
	return segs
}

func (b OutgoingBubble) DisplayText() string {
	if strings.TrimSpace(b.Text) != "" {
		return b.Text
	}
	var parts []string
	for _, s := range b.NormalizedSegments() {
		switch s.Type {
		case SegText:
			parts = append(parts, s.Text)
		case SegImage:
			parts = append(parts, "[图片]")
		case SegSticker:
			parts = append(parts, "[表情包]")
		case SegVideo:
			parts = append(parts, "[视频]")
		case SegMention:
			parts = append(parts, "@"+s.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func (m Message) TextSummary() string {
	var parts []string
	for _, s := range m.Segments {
		switch s.Type {
		case SegText:
			if strings.TrimSpace(s.Text) != "" {
				parts = append(parts, s.Text)
			}
		case SegImage:
			parts = append(parts, "[图片]")
		case SegSticker:
			if s.Text != "" {
				parts = append(parts, fmt.Sprintf("[表情包:%s]", s.Text))
			} else {
				parts = append(parts, "[表情包]")
			}
		case SegVideo:
			parts = append(parts, "[收到一段视频]")
		case SegReply:
			parts = append(parts, fmt.Sprintf("[引用消息:%s]", s.Text))
		case SegMention:
			parts = append(parts, "@"+s.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func (m Message) ImageURLs() []string {
	var urls []string
	for _, s := range m.Segments {
		if s.Type == SegImage || s.Type == SegSticker {
			// Prefer locally cached Path when available so both local and cloud LLMs receive reliable base64 media.
			if strings.TrimSpace(s.Path) != "" {
				urls = append(urls, s.Path)
			} else if strings.TrimSpace(s.URL) != "" {
				urls = append(urls, s.URL)
			}
		}
	}
	return urls
}

func SafeConvFilename(convKey string) string {
	replacer := strings.NewReplacer(":", "_", "/", "_", "\\", "_", " ", "_")
	return replacer.Replace(strings.TrimSpace(convKey))
}
