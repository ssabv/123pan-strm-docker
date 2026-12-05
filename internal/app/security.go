package app

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
)

// validateUpstreamURL 上游（123）返回的 URL 只允许 https 且 host 在白名单内（M7）。
// 默认白名单为 123pan.com / 123pan.cn 及其子域；CDN 域名不同时用
// UPSTREAM_HOST_ALLOWLIST 追加逗号分隔的域名后缀（如 cdn.example.com）。
func validateUpstreamURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New("上游链接格式异常")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("上游链接不是 https，已拒绝")
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		return errors.New("上游链接 host 为 IP，已拒绝")
	}
	allowed := []string{"123pan.com", "123pan.cn"}
	for _, extra := range strings.Split(os.Getenv("UPSTREAM_HOST_ALLOWLIST"), ",") {
		if extra = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(extra, "."))); extra != "" {
			allowed = append(allowed, extra)
		}
	}
	for _, suffix := range allowed {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return nil
		}
	}
	return errors.New("上游链接 host 不在白名单，已拒绝")
}
