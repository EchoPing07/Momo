package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"momo/internal/config"
)

type LLMClient struct {
	cfgMgr *config.Manager
}

func NewLLMClient(cfgMgr *config.Manager) *LLMClient {
	return &LLMClient{cfgMgr: cfgMgr}
}

type ChatMessage struct {
	Role      string
	Text      string
	ImageURLs []string
}

type openAIRequest struct {
	Model       string          `json:"model"`
	Messages    []openAIMessage `json:"messages"`
	Temperature float64         `json:"temperature"`
}

type openAIMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type openAIContentPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *openAIImageURL `json:"image_url,omitempty"`
}

type openAIImageURL struct {
	URL string `json:"url"`
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Content          any    `json:"content"`
			ReasoningContent string `json:"reasoning_content,omitempty"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}

func (c *LLMClient) Chat(ctx context.Context, role string, messages []ChatMessage) (string, error) {
	ep := c.cfgMgr.ResolveLLM(role)
	if strings.TrimSpace(ep.BaseURL) == "" {
		return "", fmt.Errorf("llm base_url is empty for role %q", role)
	}
	if strings.TrimSpace(ep.Model) == "" {
		return "", fmt.Errorf("llm model is empty for role %q", role)
	}
	if strings.TrimSpace(ep.APIKey) == "" {
		return "", fmt.Errorf("llm api_key is not configured (请先在 config.yaml 或 WebUI 右上角「API 设置」中填写 API Key)")
	}

	temp := 0.7
	if ep.Temperature != nil {
		temp = *ep.Temperature
	}

	oaiMsgs := make([]openAIMessage, 0, len(messages))
	for _, m := range messages {
		if len(m.ImageURLs) == 0 {
			oaiMsgs = append(oaiMsgs, openAIMessage{
				Role:    m.Role,
				Content: m.Text,
			})
			continue
		}
		var parts []openAIContentPart
		if strings.TrimSpace(m.Text) != "" {
			parts = append(parts, openAIContentPart{
				Type: "text",
				Text: m.Text,
			})
		}
		for _, img := range m.ImageURLs {
			resolved, err := resolveImageURL(img)
			if err != nil || resolved == "" {
				continue
			}
			parts = append(parts, openAIContentPart{
				Type:     "image_url",
				ImageURL: &openAIImageURL{URL: resolved},
			})
		}
		if len(parts) == 0 {
			oaiMsgs = append(oaiMsgs, openAIMessage{Role: m.Role, Content: m.Text})
		} else {
			oaiMsgs = append(oaiMsgs, openAIMessage{Role: m.Role, Content: parts})
		}
	}

	payload := openAIRequest{
		Model:       ep.Model,
		Messages:    oaiMsgs,
		Temperature: temp,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal llm request: %w", err)
	}

	endpoint := strings.TrimRight(ep.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build llm request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ep.APIKey)

	timeout := time.Duration(ep.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("llm http request (%s): %w", role, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return "", fmt.Errorf("read llm response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(respBytes))
		if len(snippet) > 400 {
			snippet = snippet[:400] + "..."
		}
		return "", fmt.Errorf("llm api status %d (%s): %s", resp.StatusCode, role, snippet)
	}

	var parsed openAIResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", fmt.Errorf("parse llm response json: %w", err)
	}
	if parsed.Error != nil {
		return "", fmt.Errorf("llm api error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("llm returned empty choices")
	}

	text := extractContentText(parsed.Choices[0].Message.Content)
	return strings.TrimSpace(text), nil
}

func extractContentText(v any) string {
	switch c := v.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, item := range c {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func resolveImageURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.HasPrefix(raw, "data:") || strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw, nil
	}
	data, err := os.ReadFile(raw)
	if err != nil {
		return "", err
	}
	mimeType := mime.TypeByExtension(filepath.Ext(raw))
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	return fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(data)), nil
}
