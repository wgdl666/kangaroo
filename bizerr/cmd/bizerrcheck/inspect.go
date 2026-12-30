package main

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"strconv"
	"strings"
)

const bizPackage = "github.com/wgdl666/kangaroo/bizerr"
const grpcStatus = "google.golang.org/grpc/status"

func (s *scan) inspect(name string, data []byte, diff changes, codes catalog) error {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, name, data, parser.ParseComments)
	if err != nil {
		return err
	}
	aliases := map[string]string{}
	changedImports := map[string]bool{}
	for _, spec := range f.Imports {
		pkg, _ := strconv.Unquote(spec.Path.Value)
		local := path.Base(pkg)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		switch pkg {
		case "fmt", "errors", bizPackage, grpcStatus:
			if local == "." {
				s.report(fs.PositionFor(spec.Pos(), false), false, "use a named import for %s", pkg)
			}
		}
		aliases[local] = pkg
		changedImports[local] = diff.touches(fs, spec)
	}
	controls := map[int]string{}
	for _, group := range f.Comments {
		for _, c := range group.List {
			line := fs.PositionFor(c.Pos(), false).Line
			if strings.HasPrefix(c.Text, "//bizerr:control ") {
				controls[line+1] = strings.TrimSpace(strings.TrimPrefix(c.Text, "//bizerr:control "))
			}
		}
	}
	// 调用跨行时，连同所属 return / 赋值语句一起判定。不能因构造表达式本身未变而漏检。
	var parents []ast.Node
	values := map[*ast.Object]origin{}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		parents = append(parents, n)
		s.protocolCodes(fs, parents, values, diff)
		diff.trackValues(fs, n, values)
		if ret, ok := n.(*ast.ReturnStmt); ok {
			s.reviewSDK(fs, ret, aliases, values, diff)
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		target, changedTarget := diff.source(fs, call.Fun, values)
		sel, ok := target.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok || x.Obj != nil {
			return true
		}
		pkg, fn := aliases[x.Name], sel.Sel.Name
		std := pkg == "fmt" && fn == "Errorf" || pkg == "errors" && fn == "New"
		grpc := pkg == grpcStatus && (fn == "Error" || fn == "Errorf" || fn == "New" || fn == "Newf")
		biz := pkg == bizPackage && (fn == "Wrap" || fn == "Wrapf" || fn == "New" || fn == "Errorf")
		if !std && !grpc && !biz {
			return true
		}
		var stmt ast.Node = call
		var function string
		var entry bool
		var global *ast.ValueSpec
		for i := len(parents) - 2; i >= 0; i-- {
			switch p := parents[i].(type) {
			case *ast.ReturnStmt, *ast.AssignStmt, *ast.ExprStmt, *ast.ValueSpec, *ast.SendStmt:
				if stmt == call {
					stmt = p
				}
				if spec, ok := p.(*ast.ValueSpec); ok {
					global = spec
				}
			case *ast.FuncDecl:
				function = p.Name.Name
				if p.Recv != nil && p.Name.IsExported() {
					for _, arg := range p.Type.Params.List {
						if strings.HasSuffix(types.ExprString(arg.Type), "Request") {
							entry = true
						}
					}
				}
				i = 0
			case *ast.FuncLit:
				function = "<closure>"
				i = 0
			}
		}
		start := fs.PositionFor(stmt.Pos(), false).Line
		var code ast.Expr
		var changedCode bool
		if biz && len(call.Args) > 0 {
			code, changedCode = diff.source(fs, call.Args[0], values)
		}
		if !diff.touches(fs, stmt) && !changedCode && !changedTarget && !changedImports[x.Name] {
			return true
		}
		pos := fs.PositionFor(call.Pos(), false)
		if std && global != nil && function == "" && len(global.Names) == 1 && strings.HasPrefix(strings.ToLower(global.Names[0].Name), "err") {
			s.report(pos, true, "sentinel %s: verify local control flow and boundary normalization", global.Names[0].Name)
			return true
		}
		if !biz {
			if reason := controls[start]; reason != "" {
				s.report(pos, true, "control flow: %s", reason)
			} else if grpc && (entry || isAdapter(name, function)) {
				s.report(pos, true, "verify %s is the outer gRPC adapter and preserves the contract", function)
			} else {
				s.report(pos, false, "%s.%s in %s: use bizerr or document the control-flow exception", path.Base(pkg), fn, function)
			}
			return true
		}
		if len(call.Args) < 2 {
			s.report(pos, false, "missing business code or message")
			return true
		}
		validateCode(s, pos, fs, code, codes, aliases)
		if fn == "New" || fn == "Errorf" {
			for _, arg := range call.Args[1:] {
				if losesCause(arg) {
					s.report(pos, false, "bizerr.%s drops the cause; use Wrap or Wrapf", fn)
					break
				}
			}
		}
		return true
	})
	return nil
}

// Git 的差异按物理行定位，不受源码中的 //line 指令影响。
func (c changes) touches(fs *token.FileSet, n ast.Node) bool {
	return c.covers(fs.PositionFor(n.Pos(), false).Line, fs.PositionFor(n.End(), false).Line)
}

// 保存赋值时的来源。后续重用 code 或 err 时，已有副本不受影响。
type origin struct {
	expr    ast.Expr
	changed bool
}

func (c changes) source(fs *token.FileSet, expr ast.Expr, values map[*ast.Object]origin) (ast.Expr, bool) {
	changed := c.touches(fs, expr)
	expr = ast.Unparen(expr)
	if id, ok := expr.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind == ast.Var {
		if src, ok := values[id.Obj]; ok {
			return src.expr, changed || src.changed
		}
	}
	return expr, changed
}

func isAdapter(file, fn string) bool {
	p := "/" + file
	return strings.Contains(p, "/server/") || strings.Contains(p, "/grpc/") || strings.Contains(p, "/rpc/") ||
		strings.Contains(path.Base(file), "grpc") || strings.Contains(path.Base(file), "rpc_error") ||
		strings.HasSuffix(fn, "RPCError") || strings.HasSuffix(fn, "ToStatus") || strings.HasSuffix(fn, "StatusError")
}

func validateCode(s *scan, pos token.Position, fs *token.FileSet, arg ast.Expr, codes catalog, aliases map[string]string) {
	arg = ast.Unparen(arg)
	// go/types 只求值无外部依赖的常量表达式，不加载业务模块或执行其构建脚本。
	if v, e := types.Eval(fs, nil, token.NoPos, types.ExprString(arg)); e == nil && v.Value != nil {
		s.report(pos, false, "literal business code: reference a registered BizCode constant")
		return
	}
	var name string
	switch a := arg.(type) {
	case *ast.Ident:
		name = a.Name
		if !strings.HasPrefix(name, "BizCode") && (a.Obj != nil && a.Obj.Kind == ast.Con || a.Obj == nil && s.otherConstants[path.Join(path.Dir(pos.Filename), name)]) {
			s.report(pos, false, "unregistered constant %s", name)
			return
		}
	case *ast.SelectorExpr:
		if id, ok := a.X.(*ast.Ident); ok && aliases[id.Name] != "" {
			name = a.Sel.Name
			if !strings.HasPrefix(name, "BizCode") {
				for dir, mod := range s.modules {
					pkg := aliases[id.Name]
					if (pkg == mod || strings.HasPrefix(pkg, mod+"/")) && s.otherConstants[path.Join(dir, strings.TrimPrefix(pkg, mod), name)] {
						s.report(pos, false, "unregistered constant %s", name)
						return
					}
				}
			}
		}
	}
	if strings.HasPrefix(name, "BizCode") {
		def, ok := codes[name]
		if !ok && s.externalPackage(pos.Filename, arg, aliases) {
			s.report(pos, true, "verify imported code %s in its owning service", name)
		} else if !ok || def.code == 0 {
			s.report(pos, false, "undefined or zero code %s", name)
		}
		return
	}
	// 协议透传、集中封装参数和跨包动态值无法只靠语法判定归属。
	s.report(pos, true, "verify dynamic code comes from a registered constant or forwarded protocol")
}

func losesCause(n ast.Expr) bool {
	bad := false
	ast.Inspect(n, func(node ast.Node) bool {
		switch v := node.(type) {
		case *ast.CallExpr:
			if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && len(v.Args) == 0 {
				bad = true
			}
		case *ast.Ident:
			if v.Name == "err" || v.Name == "cause" {
				bad = true
			}
		}
		return !bad
	})
	return bad
}

// 来自挂载到其他服务编译的源码（如 worker overlay）的常量引用按来源复核。
func (s *scan) externalPackage(file string, arg ast.Expr, aliases map[string]string) bool {
	sel, ok := arg.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || aliases[id.Name] == "" {
		return false
	}
	for d := path.Dir(file); ; d = path.Dir(d) {
		if mod, ok := s.modules[d]; ok {
			return !strings.HasPrefix(aliases[id.Name], mod+"/") && aliases[id.Name] != mod
		}
		if d == "." {
			return true
		}
	}
}

// 赋值左侧、map 键和右值可能分行，按完整语句及值的来源判定变更。
func (s *scan) protocolCodes(fs *token.FileSet, parents []ast.Node, values map[*ast.Object]origin, diff changes) {
	node := parents[len(parents)-1]
	switch p := node.(type) {
	case *ast.KeyValueExpr:
		s.protocolValue(fs, node, p.Key, p.Value, values, diff)
	case *ast.AssignStmt:
		if len(p.Rhs) == len(p.Lhs) {
			for i, r := range p.Rhs {
				s.protocolValue(fs, node, p.Lhs[i], r, values, diff)
			}
		}
	case *ast.ValueSpec:
		if len(p.Values) == len(p.Names) {
			for i, r := range p.Values {
				s.protocolValue(fs, node, p.Names[i], r, values, diff)
			}
		}
	case *ast.ReturnStmt:
		for i := len(parents) - 2; i >= 0; i-- {
			switch fn := parents[i].(type) {
			case *ast.FuncLit:
				return
			case *ast.FuncDecl:
				if strings.HasSuffix(strings.ToLower(fn.Name.Name), "code") {
					for _, r := range p.Results {
						s.protocolValue(fs, node, fn.Name, r, values, diff)
					}
				}
				return
			}
		}
	}
}

// biz_code 的非零裸值绕过了登记。通用 code 可能是第三方枚举，只提示核对七位值。
func (s *scan) protocolValue(fs *token.FileSet, node ast.Node, field, value ast.Expr, values map[*ast.Object]origin, diff changes) {
	switch f := field.(type) {
	case *ast.IndexExpr:
		field = f.Index
	case *ast.SelectorExpr:
		field = f.Sel
	}
	var key string
	switch f := field.(type) {
	case *ast.Ident:
		key = f.Name
	case *ast.BasicLit:
		if f.Kind == token.STRING {
			key, _ = strconv.Unquote(f.Value)
		}
	}
	key = strings.ToLower(key)
	if !strings.HasSuffix(key, "code") {
		return
	}
	src, changed := diff.source(fs, value, values)
	if !changed && !diff.touches(fs, node) && !diff.touches(fs, field) {
		return
	}
	// 类型转换、括号、负数和常量运算一并检查，不执行目标代码。
	v, err := types.Eval(fs, nil, token.NoPos, types.ExprString(src))
	if err != nil || v.Value == nil {
		return
	}
	var code int64
	switch v.Value.Kind() {
	case constant.Int:
		code, _ = constant.Int64Val(v.Value)
	case constant.String:
		code, _ = strconv.ParseInt(constant.StringVal(v.Value), 10, 64)
	}
	if code == 0 {
		return
	}
	pos := fs.PositionFor(value.Pos(), false)
	if key == "biz_code" || key == "bizcode" {
		s.report(pos, false, "literal business code in %s: reference a registered BizCode constant", key)
	} else if code >= 1000000 && code <= 9999999 {
		s.report(pos, true, "verify literal protocol code %d against the owning service", code)
	}
}

// 只追踪同一标识符最近的赋值。局部同名变量由解析器区分，不把复用的 err
// 一直归到第一次声明；分支汇合和跨函数值仍须人工判断。
func (c changes) trackValues(fs *token.FileSet, node ast.Node, values map[*ast.Object]origin) {
	var lhs, rhs []ast.Expr
	switch n := node.(type) {
	case *ast.AssignStmt:
		lhs, rhs = n.Lhs, n.Rhs
	case *ast.ValueSpec:
		for _, id := range n.Names {
			lhs = append(lhs, id)
		}
		rhs = n.Values
	default:
		return
	}
	// Go 的多重赋值先求出所有右值，再更新左值。
	sources := make([]origin, len(rhs))
	for i, e := range rhs {
		sources[i].expr, sources[i].changed = c.source(fs, e, values)
		sources[i].changed = sources[i].changed || c.touches(fs, node)
	}
	for i, x := range lhs {
		id, ok := x.(*ast.Ident)
		if !ok || id.Obj == nil {
			continue
		}
		delete(values, id.Obj)
		if len(lhs) == len(rhs) {
			values[id.Obj] = sources[i]
		} else if len(rhs) == 1 && i == len(lhs)-1 {
			values[id.Obj] = sources[0]
		}
	}
}

// 仅复核可能实际返回错误的常用 SDK 调用。类型转换、格式化函数和构造
// Handler 等非错误值不能仅凭包名判定。也要覆盖只改了来源赋值的增量。
func (s *scan) reviewSDK(fs *token.FileSet, ret *ast.ReturnStmt, aliases map[string]string, values map[*ast.Object]origin, diff changes) {
	if len(ret.Results) == 0 {
		return
	}
	expr := ast.Unparen(ret.Results[len(ret.Results)-1])
	var changed bool
	if id, ok := expr.(*ast.Ident); ok && id.Obj != nil && (id.Name == "e" || strings.HasSuffix(strings.ToLower(id.Name), "err")) {
		expr, changed = diff.source(fs, expr, values)
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok || !changed && !diff.touches(fs, ret) && !diff.touches(fs, call) {
		return
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	fn := sel.Sel.Name
	if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil && aliases[id.Name] != "" {
		pkg := aliases[id.Name]
		switch pkg {
		case "os", "io", "net/http", "database/sql", "encoding/json", "google.golang.org/grpc", "strconv", "os/exec", "net/url":
			switch fn {
			case "ReadFile", "WriteFile", "ReadDir", "Readlink", "Create", "CreateTemp", "Mkdir", "MkdirAll", "MkdirTemp", "Open", "OpenFile", "Rename", "Remove", "RemoveAll", "Chmod", "Chown", "Lchown", "Stat", "Lstat", "Getwd", "UserHomeDir", "Executable", "Pipe", "Setenv", "Chdir",
				"Copy", "CopyN", "CopyBuffer", "ReadAll", "ReadFull", "ReadAtLeast", "WriteString", "NewRequest", "NewRequestWithContext", "Get", "Head", "Post", "PostForm", "ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS", "ParseTime", "Parse", "ParseQuery", "ParseRequestURI", "PathUnescape", "QueryUnescape",
				"Marshal", "MarshalIndent", "Unmarshal", "Compact", "Indent", "Atoi", "ParseBool", "ParseInt", "ParseUint", "ParseFloat", "Unquote", "NewClient", "Dial", "DialContext", "LookPath":
			default:
				return
			}
		default:
			if !strings.HasPrefix(pkg, "github.com/aws/") && !strings.HasPrefix(pkg, "github.com/aliyun/") {
				return
			}
		}
	} else {
		switch fn {
		case "QueryContext", "ExecContext", "BeginTx", "GetObject", "PutObject", "Do", "RoundTrip", "Scan", "Commit", "PingContext":
		case "Exec", "Query", "Begin", "Ping", "Err":
			// pgx 没有 Context 后缀。只匹配常用数据库接收者，不把
			// ctx.Err() 和 URL.Query() 误当成裸数据库错误。
			var recv string
			switch v := sel.X.(type) {
			case *ast.Ident:
				recv = v.Name
			case *ast.SelectorExpr:
				recv = v.Sel.Name
			}
			recv = strings.ToLower(recv)
			if fn == "Err" {
				if recv != "rs" && recv != "row" && !strings.HasSuffix(recv, "rows") {
					return
				}
			} else if recv != "db" && recv != "tx" && recv != "conn" && recv != "pool" && recv != "pg" {
				return
			}
		case "Decode", "Encode":
			c, ok := sel.X.(*ast.CallExpr)
			if !ok {
				return
			}
			maker, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || (maker.Sel.Name != "NewDecoder" && maker.Sel.Name != "NewEncoder") {
				return
			}
		default:
			return
		}
	}
	// 复核信息不能输出接收方参数，例如 SQL、URL、令牌和请求体。
	name := fn
	if id, ok := sel.X.(*ast.Ident); ok {
		name = id.Name + "." + fn
	}
	s.report(fs.PositionFor(ret.Pos(), false), true, "verify %s error is normalized before crossing a business boundary", name)
}
