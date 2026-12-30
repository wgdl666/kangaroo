package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const registryPath = "bizerr/registry/services.json"

type repository string

func (r repository) git(args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = string(r)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w %s", args[0], err, stderr.String())
	}
	return b, nil
}

func (r repository) commit(rev string) (string, error) {
	if rev == "" {
		return "", nil
	}
	b, err := r.git("rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	return strings.TrimSpace(string(b)), err
}

func wanted(name string) bool {
	if name == registryPath {
		return true
	}
	if !strings.HasSuffix(name, ".go") && filepath.Base(name) != "go.mod" {
		return false
	}
	for _, s := range []string{"vendor", "third_party", "testdata", "node_modules", ".git"} {
		if strings.Contains("/"+name+"/", "/"+s+"/") {
			return false
		}
	}
	return !strings.HasSuffix(name, "_test.go")
}

// read 只读 Git 对象或当前文件，不编译、不执行被检查仓库的代码。
// 批量读 blob，避免对大仓库的每个文件启动一次 git。
func (r repository) read(rev string, registryOnly bool) (map[string][]byte, error) {
	var list []byte
	var err error
	if rev == "" {
		list, err = r.git("ls-files", "-coz", "--exclude-standard")
	} else {
		list, err = r.git("ls-tree", "-rz", rev)
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	var ids bytes.Buffer
	var paths []string
	for _, entry := range strings.Split(string(list), "\x00") {
		if entry == "" {
			continue
		}
		meta, name := "", entry
		if rev != "" {
			meta, name, _ = strings.Cut(entry, "\t")
			if !strings.HasPrefix(meta, "100") {
				continue
			}
		}
		if registryOnly != (name == registryPath) || !wanted(name) {
			continue
		}
		if rev != "" {
			paths = append(paths, name)
			fmt.Fprintln(&ids, strings.Fields(meta)[2])
			continue
		}
		path := filepath.Join(string(r), name)
		fi, e := os.Lstat(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		data, e := os.ReadFile(path)
		if e != nil {
			return nil, e
		}
		out[name] = data
	}
	if len(paths) == 0 {
		return out, nil
	}
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir = string(r)
	cmd.Stdin = &ids
	stdout, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	reader := bufio.NewReader(stdout)
	for _, file := range paths {
		var header string
		header, e = reader.ReadString('\n')
		if e != nil {
			break
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			e = fmt.Errorf("missing blob for %s", file)
			break
		}
		var size int
		size, e = strconv.Atoi(fields[2])
		if e != nil {
			break
		}
		data := make([]byte, size+1)
		if _, e = io.ReadFull(reader, data); e != nil {
			break
		}
		out[file] = data[:size]
	}
	if e != nil {
		stdout.Close()
		_ = cmd.Wait()
		return nil, e
	}
	return out, cmd.Wait()
}

type interval struct{ start, end int }
type changes []interval

func (c changes) covers(start, end int) bool {
	// nil 代表全新文件。纯删除也可能改变多行语句，检查跨越删除点的节点。
	if c == nil {
		return true
	}
	for _, h := range c {
		if h.start <= end && start <= h.end {
			return true
		}
	}
	return false
}

var hunk = regexp.MustCompile("^@@ -[0-9,]+ [+]([0-9]+)(,([0-9]+))? @@")

// 每个有差异的手写 Go 文件读取零上下文 hunk，文件名按原值传给 Git。
func (r repository) hunks(base, head, name string) (changes, error) {
	args := []string{"--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--text", "-U0", base}
	if head != "" {
		args = append(args, head)
	}
	args = append(args, "--", name)
	b, e := r.git(args...)
	if e != nil {
		return nil, e
	}
	var c changes
	for _, line := range strings.Split(string(b), "\n") {
		m := hunk.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		length := 1
		if m[3] != "" {
			length, _ = strconv.Atoi(m[3])
		}
		if length == 0 {
			c = append(c, interval{n + 1, n})
		} else {
			c = append(c, interval{n, n + length - 1})
		}
	}
	return c, nil
}
