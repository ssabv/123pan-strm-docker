package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"
)

var errUnsupportedFormat = errors.New("unsupported format")

var (
	indexHTMLBytes    []byte
	settingsYAMLBytes []byte
)

func SetEmbedded(indexHTML, settingsYAML []byte) {
	indexHTMLBytes = indexHTML
	settingsYAMLBytes = settingsYAML
}

func LoadYAMLMap(p string) map[string]any {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	m := map[string]any{}
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}

// settingsYAMLOrder: settings.yaml 固定字段顺序（对应原版 sort_keys=False 输出）
var settingsYAMLOrder = []string{
	"DATABASE_PATH",
	"WEBDAV_USERNAME",
	"WEBDAV_PASSWORD",
	"WEBDAV_HOST",
	"WEBDAV_PORT",
	"123PAN_USERNAME",
	"123PAN_PASSWORD",
	"CACHE_FOLDER_ID",
	// 保留旧版 YAML 字段顺序；当前 STRM 生成逻辑不读取此选项。
	"SPLIT_FOLDER",
}

// atomicWriteFile 临时文件 + rename 原子写，权限在 rename 前定死，
// 避免半截文件与宽权限窗口。敏感文件统一 0600。
func atomicWriteFile(p string, b []byte, perm os.FileMode) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		return err
	}
	return os.Chmod(p, perm)
}

// WriteYAMLFile settings.yaml 含网盘密码：0600 + 原子写，失败返回 error（H4）
func WriteYAMLFile(p string, m map[string]any) error {
	node := &yaml.Node{Kind: yaml.MappingNode}
	written := map[string]bool{}
	// 先按固定顺序输出已知字段
	for _, key := range settingsYAMLOrder {
		v, ok := m[key]
		if !ok {
			continue
		}
		kn := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
		vn, err := toYAMLNode(v)
		if err != nil {
			continue
		}
		node.Content = append(node.Content, kn, vn)
		written[key] = true
	}
	// 输出其余未知字段（按字母序）
	var rest []string
	for k := range m {
		if !written[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, key := range rest {
		kn := &yaml.Node{Kind: yaml.ScalarNode, Value: key}
		vn, err := toYAMLNode(m[key])
		if err != nil {
			continue
		}
		node.Content = append(node.Content, kn, vn)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		enc.Close()
		return err
	}
	enc.Close()
	return atomicWriteFile(p, buf.Bytes(), 0o600)
}

func toYAMLNode(v any) (*yaml.Node, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		enc.Close()
		return nil, err
	}
	enc.Close()
	var node yaml.Node
	if err := yaml.Unmarshal(buf.Bytes(), &node); err != nil {
		return nil, err
	}
	if len(node.Content) > 0 {
		return node.Content[0], nil
	}
	return nil, errors.New("empty")
}

func ReadJSONFile(p string) map[string]any {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}

func ReadJSONList(p string) []any {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var l []any
	if err := json.Unmarshal(b, &l); err != nil {
		return nil
	}
	return l
}

// WriteJSONFile config/cache/库/归档任务等均可能含凭据或 etag：
// 统一 0600 + 原子写，失败返回 error 由调用方上报（H4）
func WriteJSONFile(p string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicWriteFile(p, b, 0o600); err != nil {
		log.Printf("[存储] 写入 %s 失败: %v", p, err)
		return err
	}
	return nil
}

func strconvItoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

func parseInt(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}
