// Command bizerrcheck 校验业务码归属、历史兼容和变更语句。
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/wgdl666/kangaroo/bizerr/registry"
)

type options struct {
	repo                repository
	service, base, head string
	registryOnly        bool
}

func main() {
	var o options
	dir := flag.String("repo", ".", "Git repository root")
	flag.StringVar(&o.service, "service", "", "registered service name (default: origin repository name)")
	flag.StringVar(&o.base, "base", "", "base commit (default: full scan)")
	flag.StringVar(&o.head, "head", "", "candidate commit (default: working tree including untracked files)")
	flag.BoolVar(&o.registryOnly, "check-registry", false, "validate the central service registry and its history")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	o.repo = repository(*dir)
	if err := check(o, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "bizerrcheck:", err)
		os.Exit(1)
	}
}

func check(o options, out io.Writer) error {
	// 先确认服务归属，避免版本或源码读取失败掩盖服务名配置错误。登记表自检不依赖服务仓库。
	var prefix int
	if !o.registryOnly {
		names, err := registry.Parse(registry.Services)
		if err != nil {
			return err
		}
		if o.service == "" {
			remote, err := o.repo.git("remote", "get-url", "origin")
			if err != nil {
				return fmt.Errorf("cannot infer service from origin, provide -service: %w", err)
			}
			o.service = strings.TrimSuffix(path.Base(strings.TrimSpace(string(remote))), ".git")
		}
		var ok bool
		if prefix, ok = names[strings.ToLower(o.service)]; !ok {
			return fmt.Errorf("unregistered service %q", o.service)
		}
	}
	root, err := o.repo.git("rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	o.repo = repository(strings.TrimSpace(string(root)))
	if o.base, err = o.repo.commit(o.base); err != nil {
		return err
	}
	if o.head, err = o.repo.commit(o.head); err != nil {
		return err
	}
	before := map[string][]byte{}
	if o.base != "" {
		if before, err = o.repo.read(o.base, o.registryOnly); err != nil {
			return err
		}
	}
	after, err := o.repo.read(o.head, o.registryOnly)
	if err != nil {
		return err
	}
	if o.registryOnly {
		current, err := registry.Parse(after[registryPath])
		if err != nil {
			return err
		}
		if raw, ok := before[registryPath]; ok {
			old, err := registry.Parse(raw)
			if err != nil {
				return err
			}
			if err = registry.CheckUpdate(old, current); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(out, "ERR-01: %d unique service prefixes\n", len(current)); err != nil {
			return fmt.Errorf("write registry summary: %w", err)
		}
		return nil
	}
	s := &scan{out: out, prefix: prefix, modules: map[string]string{}, otherConstants: map[string]bool{}}
	for file, data := range after {
		if path.Base(file) != "go.mod" {
			continue
		}
		for _, l := range strings.Split(string(data), "\n") {
			if fields := strings.Fields(l); len(fields) >= 2 && fields[0] == "module" {
				s.modules[path.Dir(file)] = strings.Trim(fields[1], "\"")
				break
			}
		}
	}
	old, err := s.catalog(before, true)
	if err != nil {
		return err
	}
	current, err := s.catalog(after, false)
	if err != nil {
		return err
	}
	for key, v := range old {
		if next, ok := current[key]; !ok || next.code != v.code {
			s.report(v.pos, false, "keep published %s=%d (mark deprecated instead of deleting or renumbering)", key, v.code)
		}
	}
	for _, name := range goFiles(after) {
		data := after[name]
		if bytes.Equal(before[name], data) {
			continue
		}
		var diff changes
		if _, ok := before[name]; ok {
			diff, err = o.repo.hunks(o.base, o.head, name)
			if err != nil {
				return err
			}
		}
		if err = s.inspect(name, data, diff, current); err != nil {
			return err
		}
	}
	if s.writeErr == nil {
		_, s.writeErr = fmt.Fprintf(out, "ERR-01 %s (%02d): %d codes, %d violation(s), %d manual review(s)\n", o.service, prefix, len(current), s.errors, s.reviews)
	}
	if s.writeErr != nil {
		return fmt.Errorf("write ERR-01 report (violations=%d, manual reviews=%d): %w", s.errors, s.reviews, s.writeErr)
	}
	if s.errors > 0 {
		return fmt.Errorf("ERR-01 violations found")
	}
	return nil
}

type scan struct {
	out                     io.Writer
	writeErr                error
	modules                 map[string]string
	otherConstants          map[string]bool
	prefix, errors, reviews int
}

func (s *scan) report(pos token.Position, review bool, format string, args ...any) {
	level := "ERROR"
	if review {
		s.reviews++
		level = "REVIEW"
	} else {
		s.errors++
	}
	// 保留首次输出错误，仍统计全部问题，避免丢失复核项后误报成功。
	if s.writeErr == nil {
		_, s.writeErr = fmt.Fprintf(s.out, "%s:%d: %s ERR-01 %s\n", pos.Filename, pos.Line, level, fmt.Sprintf(format, args...))
	}
}

func goFiles(files map[string][]byte) []string {
	var names []string
	for name, data := range files {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		// 和 go generate 约定一致，标记必须在 package 之前，不能靠文件名跳过手写代码。
		header, _, _ := bytes.Cut(data, []byte("package "))
		skip := false
		for _, l := range bytes.Split(header, []byte("\n")) {
			if bytes.HasPrefix(l, []byte("// Code generated ")) && bytes.HasSuffix(bytes.TrimSuffix(l, []byte("\r")), []byte(" DO NOT EDIT.")) {
				skip = true
				break
			}
		}
		if !skip {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

type definition struct {
	code int
	pos  token.Position
}
type catalog map[string]definition

func (s *scan) catalog(files map[string][]byte, old bool) (catalog, error) {
	byName := catalog{}
	byNumber := map[int]string{}
	for _, name := range goFiles(files) {
		if !bytes.Contains(files[name], []byte("BizCode")) && (old || !bytes.Contains(files[name], []byte("const"))) {
			continue
		}
		fs := token.NewFileSet()
		f, err := parser.ParseFile(fs, name, files[name], 0)
		if err != nil {
			return nil, err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			decl, ok := n.(*ast.GenDecl)
			if !ok || (decl.Tok != token.CONST && decl.Tok != token.VAR) {
				return true
			}
			for _, sp := range decl.Specs {
				vs := sp.(*ast.ValueSpec)
				for _, id := range vs.Names {
					if !strings.HasPrefix(id.Name, "BizCode") {
						if !old && decl.Tok == token.CONST && f.Scope != nil && f.Scope.Lookup(id.Name) != nil {
							s.otherConstants[path.Join(path.Dir(name), id.Name)] = true
						}
						continue
					}
					pos := fs.PositionFor(id.Pos(), false)
					var value string
					if len(vs.Values) == 1 {
						if lit, ok := vs.Values[0].(*ast.BasicLit); ok && lit.Kind == token.INT {
							value = lit.Value
						}
					}
					num, _ := strconv.Atoi(value)
					typ, _ := vs.Type.(*ast.Ident)
					valid := len(value) == 7 && num/100000 == s.prefix && num/1000%100 > 0 && num%1000 > 0
					if id.Name == "BizCodeSuccess" {
						valid = value == "0"
					} else if value == "0" {
						valid = false
					}
					if !valid || decl.Tok != token.CONST || typ == nil || typ.Name != "int32" || len(vs.Names) != 1 || path.Base(name) != "bizcode.go" {
						if !old {
							s.report(pos, false, "%s must be an explicit int32 constant in bizcode.go (%02dMMNNN, MM and NNN non-zero)", id.Name, s.prefix)
						}
						continue
					}
					if prev, ok := byNumber[num]; ok && !old {
						s.report(pos, false, "duplicate code %d for %s and %s", num, prev, id.Name)
					}
					if prev, ok := byName[id.Name]; ok && !old {
						s.report(pos, false, "%s already defined at %s", id.Name, prev.pos)
					}
					byName[id.Name] = definition{num, pos}
					byNumber[num] = id.Name
				}
			}
			return true
		})
	}
	return byName, nil
}
