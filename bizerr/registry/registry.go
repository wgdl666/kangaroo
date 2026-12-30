// Package registry 在构建检查器时冻结服务号段，业务请求不依赖注册中心。
package registry

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

//go:embed services.json
var Services []byte

var serviceName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$")

// Parse 按仓库名（GitHub 不区分大小写）和号段双向查重。
func Parse(data []byte) (map[string]int, error) {
	var rows []struct {
		Service string
		Prefix  int
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("expected one non-empty service list")
	}
	names := map[string]int{}
	prefixes := map[int]string{}
	for _, r := range rows {
		n := strings.ToLower(r.Service)
		if !serviceName.MatchString(n) || r.Prefix < 10 || r.Prefix > 99 {
			return nil, fmt.Errorf("invalid service or prefix: %q %d", r.Service, r.Prefix)
		}
		if _, ok := names[n]; ok {
			return nil, fmt.Errorf("duplicate service: %s", r.Service)
		}
		if other, ok := prefixes[r.Prefix]; ok {
			return nil, fmt.Errorf("prefix %d already belongs to %s, not %s", r.Prefix, other, r.Service)
		}
		names[n], prefixes[r.Prefix] = r.Prefix, r.Service
	}
	return names, nil
}

// 升级时保留旧映射，停用的服务不能让出号段。
func CheckUpdate(old, current map[string]int) error {
	for k, v := range old {
		if current[k] != v {
			return fmt.Errorf("cannot remove or reassign %s (%d)", k, v)
		}
	}
	return nil
}
