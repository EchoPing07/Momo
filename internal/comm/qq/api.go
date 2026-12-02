package qq

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"momo/internal/comm"
)

const (
	DefaultAPIBaseURL     = "https://api.bot.qq.com"
	DefaultSandboxBaseURL = "https://sandbox.api.sgroup.qq.com"
	DefaultTokenURL       = "https://api.bot.qq.com/app/getAppAccessToken"
	tokenRefreshBuffer    = 60 * time.Second
	maxDirectUploadBytes  = 5 * 1024 * 1024  // QQ /files file_data direct base64 upload limit: 5MB
	maxInboundMediaBytes  = 20 * 1024 * 1024 // Inbound media download safety cap: 20MB
	md510MBytes           = 10002432         // Official QQ upload_prepare md5_10m prefix size
	infoCacheTTL          = 10 * time.Minute
)

// TokenManager caches and automatically refreshes QQ Bot AccessToken.
type TokenManager struct {
	appID        string
	clientSecret string
	tokenURL     string
	httpClient   *http.Client

	mu          sync.Mutex
	accessToken string
	expiresAt   time.Time
}

func NewTokenManager(appID, clientSecret, tokenURL string, httpClient *http.Client) *TokenManager {
	if strings.TrimSpace(tokenURL) == "" {
		tokenURL = DefaultTokenURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &TokenManager{
		appID:        strings.TrimSpace(appID),
		clientSecret: strings.TrimSpace(clientSecret),
		tokenURL:     strings.TrimSpace(tokenURL),
		httpClient:   httpClient,
	}
}

func (tm *TokenManager) Invalidate() {
	tm.mu.Lock()
	tm.accessToken = ""
	tm.expiresAt = time.Time{}
	tm.mu.Unlock()
}

func (tm *TokenManager) GetToken(ctx context.Context) (string, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	if tm.accessToken != "" && time.Now().Add(tokenRefreshBuffer).Before(tm.expiresAt) {
		return tm.accessToken, nil
	}

	if tm.appID == "" || tm.clientSecret == "" {
		return "", errors.New("qq app_id or client_secret is empty")
	}

	reqBody, err := json.Marshal(map[string]string{
		"appId":        tm.appID,
		"clientSecret": tm.clientSecret,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tm.tokenURL, bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := tm.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("request getAppAccessToken: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return "", fmt.Errorf("read getAppAccessToken response: %w", err)
	}

	var parsed struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   FlexInt `json:"expires_in"`
		Code        int     `json:"code"`
		ErrCode     int     `json:"err_code"`
		Message     string  `json:"message"`
		TraceID     string  `json:"trace_id"`
	}
	_ = json.Unmarshal(body, &parsed)

	// Per official docs: even on business failure, HTTP status may still be 200; inspect code/err_code first.
	errCode := parsed.Code
	if errCode == 0 {
		errCode = parsed.ErrCode
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || errCode != 0 || strings.TrimSpace(parsed.AccessToken) == "" {
		traceID := parsed.TraceID
		if traceID == "" {
			traceID = resp.Header.Get("X-Tps-trace-ID")
		}
		msg := parsed.Message
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		return "", &APIError{
			StatusCode: resp.StatusCode,
			ErrCode:    errCode,
			Message:    msg,
			TraceID:    traceID,
			Endpoint:   "/app/getAppAccessToken",
		}
	}

	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 7200 * time.Second
	}
	tm.accessToken = parsed.AccessToken
	tm.expiresAt = time.Now().Add(ttl)
	return tm.accessToken, nil
}

type cachedGroupInfo struct {
	info      *GroupInfoResponse
	expiresAt time.Time
}

type cachedUserInfo struct {
	info      *UserInfoResponse
	expiresAt time.Time
}

// APIClient wraps QQ Official Bot API v2 OpenAPI endpoints (C2C and Group only).
type APIClient struct {
	baseURL    string
	tokens     *TokenManager
	httpClient *http.Client

	cacheMu    sync.RWMutex
	groupCache map[string]cachedGroupInfo
	userCache  map[string]cachedUserInfo
}

func NewAPIClient(baseURL string, tokens *TokenManager, httpClient *http.Client) *APIClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = DefaultAPIBaseURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &APIClient{
		baseURL:    baseURL,
		tokens:     tokens,
		httpClient: httpClient,
		groupCache: make(map[string]cachedGroupInfo),
		userCache:  make(map[string]cachedUserInfo),
	}
}

func (a *APIClient) doJSON(ctx context.Context, method, path string, reqPayload any, respOut any) error {
	return a.doJSONAttempt(ctx, method, path, reqPayload, respOut, true)
}

func (a *APIClient) doJSONAttempt(ctx context.Context, method, path string, reqPayload any, respOut any, retryAuth bool) error {
	tok, err := a.tokens.GetToken(ctx)
	if err != nil {
		return err
	}

	var bodyReader io.Reader
	if reqPayload != nil {
		b, err := json.Marshal(reqPayload)
		if err != nil {
			return fmt.Errorf("marshal request %s: %w", path, err)
		}
		bodyReader = bytes.NewReader(b)
	}

	fullURL := a.baseURL + path
	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "QQBot "+tok)
	if reqPayload != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("qq http %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return fmt.Errorf("read qq response %s: %w", path, err)
	}

	if resp.StatusCode == http.StatusUnauthorized && retryAuth {
		a.tokens.Invalidate()
		return a.doJSONAttempt(ctx, method, path, reqPayload, respOut, false)
	}

	var errEnvelope struct {
		ErrCode int    `json:"err_code"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	_ = json.Unmarshal(respBytes, &errEnvelope)

	code := errEnvelope.ErrCode
	if code == 0 {
		code = errEnvelope.Code
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || code != 0 {
		traceID := errEnvelope.TraceID
		if traceID == "" {
			traceID = resp.Header.Get("X-Tps-trace-ID")
		}
		msg := errEnvelope.Message
		if msg == "" {
			msg = strings.TrimSpace(string(respBytes))
		}
		return &APIError{
			StatusCode: resp.StatusCode,
			ErrCode:    code,
			Message:    msg,
			TraceID:    traceID,
			Endpoint:   path,
		}
	}

	if respOut != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, respOut); err != nil {
			return fmt.Errorf("decode qq response %s: %w", path, err)
		}
	}
	return nil
}

func (a *APIClient) GetGateway(ctx context.Context) (*GatewayResponse, error) {
	var out GatewayResponse
	if err := a.doJSON(ctx, http.MethodGet, "/gateway", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *APIClient) SendC2CMessage(ctx context.Context, userOpenID string, req SendMessageRequest) (*SendMessageResponse, error) {
	var out SendMessageResponse
	path := fmt.Sprintf("/v2/users/%s/messages", url.PathEscape(userOpenID))
	if err := a.doJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *APIClient) SendGroupMessage(ctx context.Context, groupOpenID string, req SendMessageRequest) (*SendMessageResponse, error) {
	var out SendMessageResponse
	path := fmt.Sprintf("/v2/groups/%s/messages", url.PathEscape(groupOpenID))
	if err := a.doJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *APIClient) UploadC2CFile(ctx context.Context, userOpenID string, req UploadFileRequest) (*UploadFileResponse, error) {
	var out UploadFileResponse
	path := fmt.Sprintf("/v2/users/%s/files", url.PathEscape(userOpenID))
	if err := a.doJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *APIClient) UploadGroupFile(ctx context.Context, groupOpenID string, req UploadFileRequest) (*UploadFileResponse, error) {
	var out UploadFileResponse
	path := fmt.Sprintf("/v2/groups/%s/files", url.PathEscape(groupOpenID))
	if err := a.doJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *APIClient) GetGroupInfo(ctx context.Context, groupOpenID string) (*GroupInfoResponse, error) {
	a.cacheMu.RLock()
	if c, ok := a.groupCache[groupOpenID]; ok && time.Now().Before(c.expiresAt) {
		a.cacheMu.RUnlock()
		return c.info, nil
	}
	a.cacheMu.RUnlock()

	var out GroupInfoResponse
	path := fmt.Sprintf("/v2/groups/%s/info", url.PathEscape(groupOpenID))
	if err := a.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}

	a.cacheMu.Lock()
	a.groupCache[groupOpenID] = cachedGroupInfo{info: &out, expiresAt: time.Now().Add(infoCacheTTL)}
	a.cacheMu.Unlock()
	return &out, nil
}

func (a *APIClient) GetUserInfo(ctx context.Context, userOpenID string) (*UserInfoResponse, error) {
	a.cacheMu.RLock()
	if c, ok := a.userCache[userOpenID]; ok && time.Now().Before(c.expiresAt) {
		a.cacheMu.RUnlock()
		return c.info, nil
	}
	a.cacheMu.RUnlock()

	var out UserInfoResponse
	path := fmt.Sprintf("/v2/users/%s/info", url.PathEscape(userOpenID))
	if err := a.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}

	a.cacheMu.Lock()
	a.userCache[userOpenID] = cachedUserInfo{info: &out, expiresAt: time.Now().Add(infoCacheTTL)}
	a.cacheMu.Unlock()
	return &out, nil
}

// UploadMediaChunked uploads binary media via QQ's official chunked upload protocol
// (upload_prepare -> PUT presigned_url -> upload_part_finish -> /files with upload_id),
// supporting files up to 20MB+ without requiring a public CDN URL.
func (a *APIClient) UploadMediaChunked(ctx context.Context, isGroup bool, targetOpenID string, fileType int, binary []byte, fileName string) (string, error) {
	basePath := fmt.Sprintf("/v2/users/%s", url.PathEscape(targetOpenID))
	if isGroup {
		basePath = fmt.Sprintf("/v2/groups/%s", url.PathEscape(targetOpenID))
	}

	md5Full := md5.Sum(binary)
	sha1Full := sha1.Sum(binary)
	prefix := binary
	if len(prefix) > md510MBytes {
		prefix = prefix[:md510MBytes]
	}
	md5Prefix := md5.Sum(prefix)

	var prepare UploadPrepareResponse
	if err := a.doJSON(ctx, http.MethodPost, basePath+"/upload_prepare", UploadPrepareRequest{
		FileType: fileType,
		FileSize: strconv.Itoa(len(binary)),
		FileName: fileName,
		MD5:      hex.EncodeToString(md5Full[:]),
		SHA1:     hex.EncodeToString(sha1Full[:]),
		MD510M:   hex.EncodeToString(md5Prefix[:]),
	}, &prepare); err != nil {
		return "", err
	}
	if prepare.UploadID == "" || prepare.BlockSize <= 0 || len(prepare.Parts) == 0 {
		return "", errors.New("qq upload_prepare returned incomplete upload_id/block_size/parts")
	}

	// Production QQ API may start part indices at 1 even though docs mention 0; compute minimum index base dynamically.
	indexBase := prepare.Parts[0].Index
	for _, p := range prepare.Parts[1:] {
		if p.Index < indexBase {
			indexBase = p.Index
		}
	}
	if indexBase != 0 && indexBase != 1 {
		return "", fmt.Errorf("qq upload_prepare invalid part index base %d", indexBase)
	}

	for _, part := range prepare.Parts {
		offset := (part.Index - indexBase) * prepare.BlockSize
		if offset < 0 || offset >= len(binary) {
			return "", fmt.Errorf("qq upload part %d offset %d out of range", part.Index, offset)
		}
		end := offset + prepare.BlockSize
		if end > len(binary) {
			end = len(binary)
		}
		chunk := binary[offset:end]

		// Presigned COS URL carries its own auth; MUST NOT send QQBot Authorization header.
		putReq, err := http.NewRequestWithContext(ctx, http.MethodPut, part.PresignedURL, bytes.NewReader(chunk))
		if err != nil {
			return "", fmt.Errorf("build presigned put part %d: %w", part.Index, err)
		}
		putResp, err := a.httpClient.Do(putReq)
		if err != nil {
			return "", fmt.Errorf("put presigned part %d: %w", part.Index, err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(putResp.Body, 4096))
		putResp.Body.Close()
		if putResp.StatusCode >= 400 {
			return "", fmt.Errorf("put presigned part %d failed: http %d", part.Index, putResp.StatusCode)
		}

		chunkMD5 := md5.Sum(chunk)
		if err := a.doJSON(ctx, http.MethodPost, basePath+"/upload_part_finish", UploadPartFinishRequest{
			UploadID:  prepare.UploadID,
			PartIndex: part.Index,
			BlockSize: strconv.Itoa(len(chunk)),
			MD5:       hex.EncodeToString(chunkMD5[:]),
		}, nil); err != nil {
			return "", fmt.Errorf("upload_part_finish part %d: %w", part.Index, err)
		}
	}

	var merged UploadFileResponse
	if err := a.doJSON(ctx, http.MethodPost, basePath+"/files", UploadFileRequest{
		FileType:   fileType,
		SrvSendMsg: false,
		FileName:   fileName,
		UploadID:   prepare.UploadID,
	}, &merged); err != nil {
		return "", err
	}
	if strings.TrimSpace(merged.FileInfo) == "" {
		return "", errors.New("qq chunked merge returned empty file_info")
	}
	return merged.FileInfo, nil
}

// UploadMediaSegment uploads an image, sticker, or video Segment to QQ and returns its file_info token.
func (a *APIClient) UploadMediaSegment(ctx context.Context, isGroup bool, targetOpenID string, seg comm.Segment) (string, error) {
	fileType := FileTypeImage
	defaultExt := ".png"
	if seg.Type == comm.SegVideo {
		fileType = FileTypeVideo
		defaultExt = ".mp4"
	}

	uploadDirect := func(req UploadFileRequest) (*UploadFileResponse, error) {
		if isGroup {
			return a.UploadGroupFile(ctx, targetOpenID, req)
		}
		return a.UploadC2CFile(ctx, targetOpenID, req)
	}

	uploadBinary := func(raw []byte, fileName string) (string, error) {
		if fileType == FileTypeImage {
			if detExt := detectImageExtension(raw); detExt != "" {
				if !strings.HasSuffix(strings.ToLower(fileName), "."+detExt) {
					base := strings.TrimSuffix(fileName, filepath.Ext(fileName))
					if base == "" {
						base = "media"
					}
					fileName = base + "." + detExt
				}
			}
		}
		// Prefer official chunked upload (works up to 20MB+); fall back to direct file_data (<=5MB) if unsupported.
		if info, err := a.UploadMediaChunked(ctx, isGroup, targetOpenID, fileType, raw, fileName); err == nil {
			return info, nil
		}
		if len(raw) > maxDirectUploadBytes {
			return "", fmt.Errorf("media %s exceeds 5MB direct upload fallback limit (%d bytes)", fileName, len(raw))
		}
		res, err := uploadDirect(UploadFileRequest{
			FileType:   fileType,
			SrvSendMsg: false,
			FileName:   fileName,
			FileData:   base64.StdEncoding.EncodeToString(raw),
		})
		if err != nil {
			return "", err
		}
		return res.FileInfo, nil
	}

	// 1. Local file path
	if path := strings.TrimSpace(seg.Path); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read local media %s: %w", path, err)
		}
		name := filepath.Base(path)
		if name == "" || name == "." || name == "/" {
			name = "media" + defaultExt
		}
		return uploadBinary(raw, name)
	}

	rawURL := strings.TrimSpace(seg.URL)
	if rawURL == "" {
		return "", errors.New("media segment has neither path nor url")
	}

	// 2. Data URL (e.g. data:image/png;base64,...)
	if strings.HasPrefix(rawURL, "data:") {
		rawBytes, ext, err := decodeDataURL(rawURL)
		if err != nil {
			return "", err
		}
		if ext == "" {
			ext = defaultExt
		}
		return uploadBinary(rawBytes, "media"+ext)
	}

	// 3. HTTP/HTTPS URL -> URL upload, with automatic fallback to local download + chunked/direct upload
	if strings.HasPrefix(rawURL, "http://") || strings.HasPrefix(rawURL, "https://") {
		res, err := uploadDirect(UploadFileRequest{
			FileType:   fileType,
			URL:        rawURL,
			SrvSendMsg: false,
		})
		if err == nil {
			return res.FileInfo, nil
		}
		if rawBytes, fname, dlErr := a.downloadMediaBytes(ctx, rawURL, defaultExt, maxInboundMediaBytes); dlErr == nil {
			if info, upErr := uploadBinary(rawBytes, fname); upErr == nil {
				return info, nil
			}
		}
		return "", err
	}

	return "", fmt.Errorf("unsupported media url scheme: %s", rawURL)
}

// isTrustedQQMediaHost prevents SSRF and avoids stalling on non-QQ URLs when caching inbound attachments.
func isTrustedQQMediaHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if h == "grouppro.grouppro.qq.com" || h == "127.0.0.1" || h == "localhost" {
		return true
	}
	for _, suffix := range []string{"nt.qq.com", "nt.qq.com.cn", "ugcimg.cn", "qpic.cn", "gtimg.cn"} {
		if h == suffix || strings.HasSuffix(h, "."+suffix) {
			return true
		}
	}
	return false
}

// DownloadInboundImage caches an inbound QQ image/sticker locally under cacheDir so LLMs can read it reliably.
func (a *APIClient) DownloadInboundImage(ctx context.Context, mediaURL, cacheDir string) (string, error) {
	if strings.TrimSpace(mediaURL) == "" || strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("empty media url or cache dir")
	}
	u, err := url.Parse(mediaURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return "", fmt.Errorf("invalid media url: %q", mediaURL)
	}
	if !isTrustedQQMediaHost(u.Hostname()) {
		return "", fmt.Errorf("untrusted media host: %q", u.Hostname())
	}

	data, _, err := a.downloadMediaBytes(ctx, mediaURL, ".png", maxInboundMediaBytes)
	if err != nil {
		return "", err
	}
	ext := detectImageExtension(data)
	if ext == "" {
		ext = "png"
	}
	sum := sha256.Sum256(data)
	filename := hex.EncodeToString(sum[:16]) + "." + ext
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(cacheDir, filename)
	if _, err := os.Stat(dest); err == nil {
		return dest, nil
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}

func (a *APIClient) downloadMediaBytes(ctx context.Context, rawURL, defaultExt string, maxBytes int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("download media status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("downloaded media exceeds %d bytes", maxBytes)
	}
	name := "media" + defaultExt
	if u, err := url.Parse(rawURL); err == nil {
		base := filepath.Base(u.Path)
		if base != "" && base != "." && base != "/" && strings.Contains(base, ".") {
			name = base
		}
	}
	return data, name, nil
}

func detectImageExtension(binary []byte) string {
	switch {
	case len(binary) >= 3 && bytes.HasPrefix(binary, []byte{0xff, 0xd8, 0xff}):
		return "jpg"
	case len(binary) >= 8 && bytes.HasPrefix(binary, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "png"
	case len(binary) >= 6 && (bytes.HasPrefix(binary, []byte("GIF87a")) || bytes.HasPrefix(binary, []byte("GIF89a"))):
		return "gif"
	case len(binary) >= 12 && bytes.HasPrefix(binary, []byte("RIFF")) && bytes.Equal(binary[8:12], []byte("WEBP")):
		return "webp"
	case len(binary) >= 2 && bytes.HasPrefix(binary, []byte("BM")):
		return "bmp"
	default:
		return ""
	}
}

func decodeDataURL(dataURL string) ([]byte, string, error) {
	comma := strings.IndexByte(dataURL, ',')
	if comma < 0 {
		return nil, "", errors.New("invalid data url: missing comma")
	}
	meta := dataURL[5:comma]
	payload := dataURL[comma+1:]
	if !strings.Contains(meta, ";base64") {
		return nil, "", errors.New("unsupported non-base64 data url")
	}
	mimeType := strings.Split(meta, ";")[0]
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, "", fmt.Errorf("decode data url base64: %w", err)
	}
	ext := ""
	if exts, err := mime.ExtensionsByType(mimeType); err == nil && len(exts) > 0 {
		ext = exts[0]
		switch mimeType {
		case "image/jpeg":
			ext = ".jpg"
		case "image/png":
			ext = ".png"
		case "image/gif":
			ext = ".gif"
		case "image/webp":
			ext = ".webp"
		case "video/mp4":
			ext = ".mp4"
		}
	}
	return raw, ext, nil
}
