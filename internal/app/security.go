package app

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// validateUpstreamURL 校验上游（123）返回的直链。
// 123 实际 CDN 域名/IP 不固定，不再做域名白名单；只要求 http/https，
// 且 host 不是本机/内网地址，避免服务端跟随跳转时打到内网。
func validateUpstreamURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New("上游链接格式异常")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return errors.New("上游链接不是 http/https，已拒绝")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return errors.New("上游链接 host 为本机地址，已拒绝")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
			return errors.New("上游链接 host 为内网地址，已拒绝")
		}
	}
	return nil
}
