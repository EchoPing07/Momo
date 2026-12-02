package qq

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// QQ Bot Gateway / Webhook OpCodes (API v2).
const (
	OpDispatch           = 0
	OpHeartbeat          = 1
	OpIdentify           = 2
	OpResume             = 6
	OpReconnect          = 7
	OpInvalidSession     = 9
	OpHello              = 10
	OpHeartbeatACK       = 11
	OpHTTPCallbackACK    = 12
	OpCallbackValidation = 13
)

// QQ Bot Event Subscription Intents.
// Only GROUP_AND_C2C_EVENT (1 << 25) is subscribed by default; Guild/Channel intents are intentionally omitted.
const (
	IntentGroupAndC2CEvent = 1 << 25
)

// Supported QQ Bot Event names (C2C and Group only; Guild/Channel events are ignored).
const (
	EventReady                = "READY"
	EventResumed              = "RESUMED"
	EventC2CMessageCreate     = "C2C_MESSAGE_CREATE"
	EventGroupMessageCreate   = "GROUP_MESSAGE_CREATE"
	EventGroupAtMessageCreate = "GROUP_AT_MESSAGE_CREATE"
	EventFriendAdd            = "FRIEND_ADD"
	EventFriendDel            = "FRIEND_DEL"
	EventGroupAddRobot        = "GROUP_ADD_ROBOT"
	EventGroupDelRobot        = "GROUP_DEL_ROBOT"
)

// QQ Bot OpenAPI message types (C2C & Group).
const (
	MsgTypeText     = 0
	MsgTypeMarkdown = 2
	MsgTypeArk      = 3
	MsgTypeInput    = 6
	MsgTypeMedia    = 7
	MsgTypeCard     = 8
)

// QQ Bot OpenAPI rich media file types.
const (
	FileTypeImage = 1 // png / jpg / gif / webp
	FileTypeVideo = 2 // mp4
	FileTypeVoice = 3 // silk / mp3 / wav / flac / ogg
	FileTypeFile  = 4
)

// FlexInt unmarshals JSON integers encoded as either numbers (7200) or strings ("7200").
type FlexInt int64

func (f *FlexInt) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"") {
		unq, err := strconv.Unquote(s)
		if err != nil {
			return err
		}
		if strings.TrimSpace(unq) == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(strings.TrimSpace(unq), 10, 64)
		if err != nil {
			return err
		}
		*f = FlexInt(v)
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*f = FlexInt(v)
	return nil
}

// Payload is the unified envelope for both WebSocket Gateway and HTTP Webhook events.
type Payload struct {
	ID string          `json:"id,omitempty"`
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  int64           `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

type ValidationRequest struct {
	PlainToken string `json:"plain_token"`
	EventTS    string `json:"event_ts"`
}

type ValidationResponse struct {
	PlainToken string `json:"plain_token"`
	Signature  string `json:"signature"`
}

type HelloData struct {
	HeartbeatInterval int `json:"heartbeat_interval"`
}

type IdentifyPayload struct {
	Op int          `json:"op"`
	D  IdentifyData `json:"d"`
}

type IdentifyData struct {
	Token      string            `json:"token"`
	Intents    int               `json:"intents"`
	Shard      [2]int            `json:"shard,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
}

type ResumePayload struct {
	Op int        `json:"op"`
	D  ResumeData `json:"d"`
}

type ResumeData struct {
	Token     string `json:"token"`
	SessionID string `json:"session_id"`
	Seq       int64  `json:"seq"`
}

type HeartbeatPayload struct {
	Op int    `json:"op"`
	D  *int64 `json:"d"`
}

type ReadyEvent struct {
	Version   int     `json:"version"`
	SessionID string  `json:"session_id"`
	User      BotUser `json:"user"`
	Shard     []int   `json:"shard,omitempty"`
}

type BotUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

type Author struct {
	ID             string `json:"id,omitempty"`
	OpenID         string `json:"openid,omitempty"`
	UserOpenID     string `json:"user_openid,omitempty"`
	MemberOpenID   string `json:"member_openid,omitempty"`
	UnionOpenID    string `json:"union_openid,omitempty"`
	Username       string `json:"username,omitempty"`
	Nickname       string `json:"nickname,omitempty"`
	Nick           string `json:"nick,omitempty"`
	MemberNickname string `json:"member_nickname,omitempty"`
	MemberRole     string `json:"member_role,omitempty"`
	Avatar         string `json:"avatar,omitempty"`
	Bot            bool   `json:"bot,omitempty"`
}

type Attachment struct {
	Type         string `json:"type,omitempty"`
	ContentType  string `json:"content_type,omitempty"`
	Filename     string `json:"filename,omitempty"`
	FileUUID     string `json:"file_uuid,omitempty"`
	IsEmoji      bool   `json:"is_emoji,omitempty"`
	Height       int    `json:"height,omitempty"`
	Width        int    `json:"width,omitempty"`
	Size         int64  `json:"size,omitempty"`
	URL          string `json:"url,omitempty"`
	VoiceWavURL  string `json:"voice_wav_url,omitempty"`
	ASRReferText string `json:"asr_refer_text,omitempty"`
}

type MessageScene struct {
	Source string   `json:"source,omitempty"`
	Ext    []string `json:"ext,omitempty"`
}

func (ms *MessageScene) ExtValue(key string) string {
	if ms == nil || key == "" {
		return ""
	}
	prefix := key + "="
	for _, entry := range ms.Ext {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(entry, prefix))
		}
	}
	return ""
}

type GroupMentionUser struct {
	ID             string `json:"id,omitempty"`
	OpenID         string `json:"openid,omitempty"`
	UserOpenID     string `json:"user_openid,omitempty"`
	Username       string `json:"username,omitempty"`
	Nickname       string `json:"nickname,omitempty"`
	Nick           string `json:"nick,omitempty"`
	Bot            bool   `json:"bot,omitempty"`
	MemberOpenID   string `json:"member_openid,omitempty"`
	MemberRole     string `json:"member_role,omitempty"`
	IsYou          bool   `json:"is_you,omitempty"`
	Scope          string `json:"scope,omitempty"`
	MemberNickname string `json:"member_nickname,omitempty"`
}

type ARKData struct {
	Prompt  string         `json:"prompt,omitempty"`
	ArkType string         `json:"ark_type,omitempty"`
	ArkName string         `json:"ark_name,omitempty"`
	Fields  map[string]any `json:"fields,omitempty"`
}

type TextElement struct {
	Content string `json:"content,omitempty"`
}

type MsgElement struct {
	MsgIdx      string          `json:"msg_idx,omitempty"`
	Author      *Author         `json:"author,omitempty"`
	MessageType int             `json:"message_type,omitempty"`
	Content     string          `json:"content,omitempty"`
	Text        json.RawMessage `json:"text,omitempty"`
	TextElement *TextElement    `json:"text_element,omitempty"`
	Attachments []Attachment    `json:"attachments,omitempty"`
	ArkData     *ARKData        `json:"ark_data,omitempty"`
	MsgElements []MsgElement    `json:"msg_elements,omitempty"`
}

// C2CMessageEvent corresponds to C2C_MESSAGE_CREATE.
type C2CMessageEvent struct {
	ID           string        `json:"id"`
	Content      string        `json:"content"`
	Timestamp    string        `json:"timestamp"`
	Author       Author        `json:"author"`
	Attachments  []Attachment  `json:"attachments,omitempty"`
	MessageScene *MessageScene `json:"message_scene,omitempty"`
	MessageType  int           `json:"message_type,omitempty"`
	ArkData      *ARKData      `json:"ark_data,omitempty"`
	MsgElements  []MsgElement  `json:"msg_elements,omitempty"`
}

// GroupMessageEvent corresponds to both GROUP_MESSAGE_CREATE (full receive) and GROUP_AT_MESSAGE_CREATE (@ bot).
type GroupMessageEvent struct {
	ID               string             `json:"id"`
	Content          string             `json:"content"`
	Timestamp        string             `json:"timestamp"`
	Author           Author             `json:"author"`
	GroupOpenID      string             `json:"group_openid"`
	GroupID          string             `json:"group_id,omitempty"`
	GroupName        string             `json:"group_name,omitempty"`
	UnionGroupOpenID string             `json:"union_group_openid,omitempty"`
	MessageType      int                `json:"message_type,omitempty"`
	Mentions         []GroupMentionUser `json:"mentions,omitempty"`
	Attachments      []Attachment       `json:"attachments,omitempty"`
	MessageScene     *MessageScene      `json:"message_scene,omitempty"`
	ArkData          *ARKData           `json:"ark_data,omitempty"`
	MsgElements      []MsgElement       `json:"msg_elements,omitempty"`
}

type FriendEvent struct {
	Timestamp  FlexInt `json:"timestamp"`
	OpenID     string  `json:"openid"`
	Scene      int     `json:"scene,omitempty"`
	SceneParam string  `json:"scene_param,omitempty"`
}

type GroupRobotEvent struct {
	Timestamp        FlexInt `json:"timestamp"`
	GroupOpenID      string  `json:"group_openid"`
	UnionGroupOpenID string  `json:"union_group_openid,omitempty"`
	OpMemberOpenID   string  `json:"op_member_openid,omitempty"`
	Dismiss          bool    `json:"dismiss,omitempty"`
}

// REST API Request / Response types

type SendMessageRequest struct {
	Content          string            `json:"content,omitempty"`
	MsgType          int               `json:"msg_type"`
	Media            *MediaPayload     `json:"media,omitempty"`
	MessageReference *MessageReference `json:"message_reference,omitempty"`
	EventID          string            `json:"event_id,omitempty"`
	MsgID            string            `json:"msg_id,omitempty"`
	MsgSeq           int               `json:"msg_seq,omitempty"`
}

type MediaPayload struct {
	FileInfo string `json:"file_info"`
}

type MessageReference struct {
	MessageID string `json:"message_id"`
}

type SendMessageResponse struct {
	ID        string          `json:"id"`
	Timestamp json.RawMessage `json:"timestamp,omitempty"`
	ExtInfo   map[string]any  `json:"ext_info,omitempty"`
}

type UploadPrepareRequest struct {
	FileType int    `json:"file_type"`
	FileSize string `json:"file_size"`
	FileName string `json:"file_name"`
	MD5      string `json:"md5"`
	SHA1     string `json:"sha1"`
	MD510M   string `json:"md5_10m"`
}

type UploadPart struct {
	Index        int    `json:"index"`
	PresignedURL string `json:"presigned_url"`
}

type UploadPrepareResponse struct {
	UploadID  string       `json:"upload_id"`
	BlockSize int          `json:"block_size"`
	Parts     []UploadPart `json:"parts"`
}

type UploadPartFinishRequest struct {
	UploadID  string `json:"upload_id"`
	PartIndex int    `json:"part_index"`
	BlockSize string `json:"block_size"`
	MD5       string `json:"md5"`
}

type UploadFileRequest struct {
	FileType   int    `json:"file_type"`
	URL        string `json:"url,omitempty"`
	SrvSendMsg bool   `json:"srv_send_msg"`
	FileName   string `json:"file_name,omitempty"`
	FileData   string `json:"file_data,omitempty"`
	UploadID   string `json:"upload_id,omitempty"`
}

type UploadFileResponse struct {
	FileUUID string `json:"file_uuid"`
	FileInfo string `json:"file_info"`
	TTL      int    `json:"ttl"`
	ID       string `json:"id,omitempty"`
	RawURL   string `json:"raw_url,omitempty"`
}

type GroupInfoResponse struct {
	GroupOpenID      string   `json:"group_openid"`
	GroupName        string   `json:"group_name"`
	GroupFingerMemo  string   `json:"group_finger_memo,omitempty"`
	GroupClassText   string   `json:"group_class_text,omitempty"`
	GroupTags        []string `json:"group_tags,omitempty"`
	GroupMemberNum   int      `json:"group_member_num,omitempty"`
	UnionGroupOpenID string   `json:"union_group_openid,omitempty"`
}

type UserInfoResponse struct {
	UnionOpenID       string `json:"union_openid,omitempty"`
	Username          string `json:"username"`
	Avatar            string `json:"avatar,omitempty"`
	AllowProactiveMsg bool   `json:"allow_proactive_msg"`
}

type GatewayResponse struct {
	URL    string `json:"url"`
	Shards int    `json:"shards,omitempty"`
}

// APIError captures QQ OpenAPI error details including err_code/code and trace_id.
type APIError struct {
	StatusCode int
	ErrCode    int
	Message    string
	TraceID    string
	Endpoint   string
}

func (e *APIError) Error() string {
	if e.TraceID != "" {
		return fmt.Sprintf("qq api %s failed (http=%d, code=%d, trace_id=%s): %s", e.Endpoint, e.StatusCode, e.ErrCode, e.TraceID, e.Message)
	}
	return fmt.Sprintf("qq api %s failed (http=%d, code=%d): %s", e.Endpoint, e.StatusCode, e.ErrCode, e.Message)
}
