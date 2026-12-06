package app

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

var VIDEO_EXTS = map[string]bool{
	".mp4": true, ".mkv": true, ".ts": true, ".m2ts": true,
	".avi": true, ".mov": true, ".wmv": true, ".flv": true,
	".rmvb": true, ".webm": true, ".mpg": true, ".mpeg": true,
	".iso": true,
}

var SUBTITLE_EXTS = map[string]bool{
	".srt": true, ".ass": true, ".ssa": true, ".vtt": true,
	".sub": true, ".sup": true,
}

const BAD_CHARS = `<>:"/\\|?*`

var CATEGORY_DIRS = map[string]string{
	"电影":   "电影",
	"剧集":   "剧集",
	"动漫":   "动漫",
	"纪录片":  "纪录片",
	"综艺":   "综艺",
	"定时归档": "定时归档",
}

var spacesRe = regexp.MustCompile(`\s+`)

type FileInfo struct {
	Idx  int    `json:"idx"`
	Path string `json:"path"`
	Etag string `json:"etag"`
	Size int64  `json:"size"`
}

type Library struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CommonPath string     `json:"commonPath"`
	CreatedAt  int64      `json:"createdAt"`
	Meta       any        `json:"meta"`
	Files      []FileInfo `json:"files"`
	Category   string     `json:"category"`
}

type LibraryRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Total     int    `json:"total"`
	Video     int    `json:"video"`
	CreatedAt any    `json:"createdAt"`
	Category  string `json:"category"`
}

type SaveReq struct {
	Name     string `json:"name"`
	Content  any    `json:"content"`
	Category string `json:"category"`
}

type ModeReq struct {
	Mode string `json:"mode"`
}

type GenReq struct {
	LibID            string `json:"lib_id"`
	OutputDir        string `json:"output_dir"`
	ServerBase       string `json:"server_base"`
	IncludeSubtitles bool   `json:"include_subtitles"`
}

// flexInt64 兼容 JSON 数字与数字字符串（前端目录选择器传的 fileId 是字符串）。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
		if s == "" {
			*f = 0
			return nil
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// 容忍 123.0 这类浮点写法
		fl, ferr := strconv.ParseFloat(s, 64)
		if ferr != nil {
			return err
		}
		n = int64(fl)
	}
	*f = flexInt64(n)
	return nil
}

type ConfigReq struct {
	OutputDir        string     `json:"output_dir"`
	ServerBase       string     `json:"server_base"`
	IncludeSubtitles bool       `json:"include_subtitles"`
	PanUsername      string     `json:"pan_username"`
	PanPassword      string     `json:"pan_password"`
	CacheFolderID    *flexInt64 `json:"cache_folder_id"`
	CacheFolderName  string     `json:"cache_folder_name"`

	// Emby 反代设置（指针区分未传/传空；EmbyAPIKey 留空=不修改）
	ProxyEnable         *bool   `json:"proxy_enable"`
	ProxyPort           *int    `json:"proxy_port"`
	EmbyAddr            *string `json:"emby_addr"`
	EmbyAPIKey          *string `json:"emby_api_key"`
	ProxyPublicBase     *string `json:"proxy_public_base"`
	StrmPathMap         *string `json:"strm_path_map"`
	ProxyBlockUA        *string `json:"proxy_block_ua"`
	ProxyFallbackGlobal *bool   `json:"proxy_fallback_global"`
	ProxyLinkTTLHours   *int    `json:"proxy_link_ttl_hours"`
	ProxyPrefetchEnable *bool   `json:"proxy_prefetch_enable"`
	ProxyPrefetchTTL    *int    `json:"proxy_prefetch_ttl_hours"`
}

type UpdateLibReq struct {
	Name       string  `json:"name"`
	Category   string  `json:"category"`
	Files      any     `json:"files"`
	CommonPath *string `json:"commonPath"`
}

type PanExportReq struct {
	Folders []map[string]any `json:"folders"`
	Files   []map[string]any `json:"files"`
}

type DedupReq struct {
	LibID       string   `json:"lib_id"`
	DeletePaths []string `json:"delete_paths"`
}

type TaskState struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Progress int    `json:"progress"`
	Message  string `json:"message"`
	Result   any    `json:"result"`
	Error    string `json:"error"`
	Updated  int64  `json:"updated"`
}
