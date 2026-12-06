package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// EmbyClient 只封装反代/开户需要的少量 Emby API，避免引入额外依赖。
type EmbyClient struct {
	BaseURL string
	APIKey  string
	hc      *http.Client
}

func newEmbyClient(baseURL, apiKey string) *EmbyClient {
	return &EmbyClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		hc:      &http.Client{Timeout: 20 * time.Second},
	}
}

type EmbyUser struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Policy struct {
		IsAdministrator  bool `json:"IsAdministrator"`
		EnableAllFolders bool `json:"EnableAllFolders"`
	} `json:"Policy"`
}

func (e *EmbyClient) do(method, path string, query url.Values, body any, authToken string, out any) (int, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(b)
	}
	u := e.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case authToken != "":
		req.Header.Set("X-Emby-Token", authToken)
	case e.APIKey != "":
		req.Header.Set("X-Emby-Token", e.APIKey)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := e.hc.Do(req)
	if err != nil {
		return 0, errors.New(redactLogErr(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("emby %s %s 失败: HTTP %d %s", method, path, resp.StatusCode, truncate(string(data), 200))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// UserByID 用客户端 token 核验指定用户：Emby 没有 /Users/Me（那是 Jellyfin 的，
// Emby 会把 "Me" 当 Guid 解析报 500 Unrecognized Guid format），只能走 /Users/{Id}。
// 非管理员 token 只能查自己，查别人会被 Emby 拒绝，可防伪造 UserId 提示。
func (e *EmbyClient) UserByID(token, userID string) (*EmbyUser, error) {
	if strings.TrimSpace(token) == "" || strings.TrimSpace(userID) == "" {
		return nil, errors.New("缺少 Emby 访问令牌或用户 ID")
	}
	var u EmbyUser
	if _, err := e.do(http.MethodGet, "/Users/"+url.PathEscape(userID), nil, nil, token, &u); err != nil {
		return nil, err
	}
	if u.ID == "" {
		return nil, errors.New("Emby 未返回用户信息")
	}
	return &u, nil
}

// UserByIDAdmin 用服务端 API Key 查用户（含 Policy.IsAdministrator）。
// 管理员判定必须看这个字段：管理员账号若曾被绑过邀请记录（或绑定记录
// 误存了管理员 Guid），只按“有没有绑定”判定会把管理员当邀请用户拒绝
// 外部 STRM。无 API Key 时报错，调用方回退旧判定。
func (e *EmbyClient) UserByIDAdmin(userID string) (*EmbyUser, error) {
	if strings.TrimSpace(e.APIKey) == "" {
		return nil, errors.New("未配置 Emby API Key")
	}
	if strings.TrimSpace(userID) == "" {
		return nil, errors.New("缺少用户 ID")
	}
	var u EmbyUser
	if _, err := e.do(http.MethodGet, "/Users/"+url.PathEscape(userID), nil, nil, "", &u); err != nil {
		return nil, err
	}
	if u.ID == "" {
		return nil, errors.New("Emby 未返回用户信息")
	}
	return &u, nil
}

// ListUsers 列全部用户（管理员/API Key 凭据）。管理员级凭据认不出
// 具体主人时，用它找唯一管理员，避免把管理员认成 UserId 提示里的
// 邀请用户。
func (e *EmbyClient) ListUsers(token string) ([]EmbyUser, error) {
	var out []EmbyUser
	if _, err := e.do(http.MethodGet, "/Users", nil, nil, token, &out); err != nil {
		return nil, err
	}
	return out, nil
}

type EmbySession struct {
	UserID      string `json:"UserId"`
	DeviceID    string `json:"DeviceId"`
	AccessToken string `json:"AccessToken"`
}

// Sessions 用客户端 token 查会话列表（无 UserId 提示时的兜底识别）。
func (e *EmbyClient) Sessions(token string) ([]EmbySession, error) {
	var out []EmbySession
	if _, err := e.do(http.MethodGet, "/Sessions", nil, nil, token, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SessionsByAPIKey 用服务端 API Key 查全部会话。Emby 只对管理员/API Key
// 在会话里返回 AccessToken，可按 token 精确匹配会话主人——这是唯一能
// 区分同设备多账号的识别方式（按 DeviceId 猜会把管理员/邀请用户认反）。
func (e *EmbyClient) SessionsByAPIKey() ([]EmbySession, error) {
	if strings.TrimSpace(e.APIKey) == "" {
		return nil, errors.New("未配置 Emby API Key")
	}
	var out []EmbySession
	if _, err := e.do(http.MethodGet, "/Sessions", nil, nil, "", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// UserByToken 仅 Jellyfin 支持 /Users/Me，Emby 上会 500，作兼容兜底。
func (e *EmbyClient) UserByToken(token string) (*EmbyUser, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("缺少 Emby 访问令牌")
	}
	var u EmbyUser
	if _, err := e.do(http.MethodGet, "/Users/Me", nil, nil, token, &u); err != nil {
		return nil, err
	}
	if u.ID == "" {
		return nil, errors.New("Emby 未返回用户信息")
	}
	return &u, nil
}

func (e *EmbyClient) CreateUser(name string) (*EmbyUser, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("请输入 Emby 用户名")
	}
	var u EmbyUser
	if _, err := e.do(http.MethodPost, "/Users/New", nil, map[string]any{"Name": name}, "", &u); err != nil {
		return nil, err
	}
	if u.ID == "" {
		return nil, errors.New("Emby 创建用户失败：未返回用户 ID")
	}
	return &u, nil
}

func (e *EmbyClient) SetPassword(userID, password string) error {
	body := map[string]any{"CurrentPw": "", "NewPw": password, "ResetPassword": false}
	_, err := e.do(http.MethodPost, "/Users/"+url.PathEscape(userID)+"/Password", nil, body, "", nil)
	return err
}

// SetBasicPolicy 关闭管理员、放开全部媒体库、限制并发，避免受邀用户越权
func (e *EmbyClient) SetBasicPolicy(userID string, maxStreams int) error {
	if maxStreams <= 0 {
		maxStreams = 2
	}
	policy := map[string]any{
		"IsAdministrator":                 false,
		"IsHidden":                        false,
		"IsDisabled":                      false,
		"EnableAllFolders":                true,
		"EnabledFolders":                  []string{},
		"EnableRemoteControlOfOtherUsers": false,
		"EnableSharedDeviceControl":       false,
		"EnableLiveTvManagement":          false,
		"EnableLiveTvAccess":              true,
		"EnableMediaPlayback":             true,
		"EnableAudioPlaybackTranscoding":  true,
		"EnableVideoPlaybackTranscoding":  true,
		"EnablePlaybackRemuxing":          true,
		"EnableContentDownloading":        false,
		"EnableSyncTranscoding":           false,
		"SimultaneousStreamLimit":         maxStreams,
	}
	_, err := e.do(http.MethodPost, "/Users/"+url.PathEscape(userID)+"/Policy", nil, policy, "", nil)
	return err
}

func (e *EmbyClient) DeleteUser(userID string) error {
	_, err := e.do(http.MethodDelete, "/Users/"+url.PathEscape(userID), nil, nil, "", nil)
	return err
}

// ItemPath 取媒体条目的本地路径（.strm 指针文件），只取一个字段
func (e *EmbyClient) ItemPath(itemID string) (string, error) {
	var res struct {
		Items []struct {
			ID   string `json:"Id"`
			Path string `json:"Path"`
		} `json:"Items"`
	}
	q := url.Values{}
	q.Set("Ids", itemID)
	q.Set("Fields", "Path")
	if _, err := e.do(http.MethodGet, "/Items", q, nil, "", &res); err != nil {
		return "", err
	}
	for _, it := range res.Items {
		if it.ID == itemID && it.Path != "" {
			return it.Path, nil
		}
	}
	if len(res.Items) > 0 && res.Items[0].Path != "" {
		return res.Items[0].Path, nil
	}
	return "", errors.New("Emby 未返回媒体源路径")
}

// EmbyMediaSource Emby 已解析的媒体来源：.strm 条目的 Path 是 STRM 内容 URL、
// Protocol 为 Http（照 MediaWarp handler/emby.go 的用法，不读本机 .strm 文件）。
type EmbyMediaSource struct {
	ID        string `json:"Id"`
	Path      string `json:"Path"`
	Protocol  string `json:"Protocol"`
	Container string `json:"Container"`
}

type EmbyItemMedia struct {
	ID           string            `json:"Id"`
	Path         string            `json:"Path"`
	MediaSources []EmbyMediaSource `json:"MediaSources"`
}

// ItemMedia 照 MediaWarp ItemsServiceQueryItem：Fields=Path,MediaSources 查条目，
// 拿到 .strm 文件路径与 Emby 解析出的内容 URL，无需本机路径映射/读文件。
func (e *EmbyClient) ItemMedia(itemID string) (*EmbyItemMedia, error) {
	var res struct {
		Items []EmbyItemMedia `json:"Items"`
	}
	q := url.Values{}
	q.Set("Ids", itemID)
	q.Set("Limit", "1")
	q.Set("Fields", "Path,MediaSources")
	q.Set("Recursive", "true")
	if _, err := e.do(http.MethodGet, "/Items", q, nil, "", &res); err != nil {
		return nil, err
	}
	for i := range res.Items {
		if res.Items[i].ID == itemID {
			return &res.Items[i], nil
		}
	}
	if len(res.Items) > 0 {
		return &res.Items[0], nil
	}
	return nil, errors.New("Emby 未返回媒体条目")
}

// Authenticate 校验用户名密码（开户后自检，确保用户真的能登录）
func (e *EmbyClient) Authenticate(username, password string) (*EmbyUser, error) {
	var res struct {
		User EmbyUser `json:"User"`
	}
	body := map[string]any{"Username": username, "Pw": password}
	if _, err := e.do(http.MethodPost, "/Users/AuthenticateByName", nil, body, "", &res); err != nil {
		return nil, err
	}
	if res.User.ID == "" {
		return nil, errors.New("Emby 登录自检失败")
	}
	return &res.User, nil
}

// NextEpisode 确定下一集：同季 IndexNumber+1，没有则下一季第一集。
// 不是剧集/确定不了返回空 id（调用方只缓存当前集）。
func (e *EmbyClient) NextEpisode(itemID string) (string, string, error) {
	type ep struct {
		ID                string `json:"Id"`
		Path              string `json:"Path"`
		Type              string `json:"Type"`
		SeriesID          string `json:"SeriesId"`
		IndexNumber       *int   `json:"IndexNumber"`
		ParentIndexNumber *int   `json:"ParentIndexNumber"`
	}
	var cur struct {
		Items []ep `json:"Items"`
	}
	q := url.Values{}
	q.Set("Ids", itemID)
	q.Set("Fields", "Path,SeriesId,IndexNumber,ParentIndexNumber")
	if _, err := e.do(http.MethodGet, "/Items", q, nil, "", &cur); err != nil {
		return "", "", err
	}
	if len(cur.Items) == 0 {
		return "", "", nil
	}
	c := cur.Items[0]
	if c.SeriesID == "" || c.IndexNumber == nil || c.ParentIndexNumber == nil {
		return "", "", nil
	}
	var all struct {
		Items []ep `json:"Items"`
	}
	q = url.Values{}
	q.Set("Fields", "Path,IndexNumber,ParentIndexNumber")
	if _, err := e.do(http.MethodGet, "/Shows/"+url.PathEscape(c.SeriesID)+"/Episodes", q, nil, "", &all); err != nil {
		return "", "", err
	}
	var next *ep
	for i := range all.Items {
		it := &all.Items[i]
		if it.IndexNumber == nil || it.ParentIndexNumber == nil || it.Path == "" {
			continue
		}
		sameSeasonNext := *it.ParentIndexNumber == *c.ParentIndexNumber && *it.IndexNumber == *c.IndexNumber+1
		nextSeason := *it.ParentIndexNumber == *c.ParentIndexNumber+1
		if !sameSeasonNext && !nextSeason {
			continue
		}
		if next == nil ||
			*it.ParentIndexNumber < *next.ParentIndexNumber ||
			(*it.ParentIndexNumber == *next.ParentIndexNumber && *it.IndexNumber < *next.IndexNumber) {
			next = it
		}
	}
	if next == nil {
		return "", "", nil
	}
	return next.ID, next.Path, nil
}
