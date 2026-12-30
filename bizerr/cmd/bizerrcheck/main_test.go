package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) (options, func(string, string), func(...string)) {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%s: %s", e, b)
		}
	}
	put := func(name, src string) {
		t.Helper()
		f := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(f), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("remote", "add", "origin", "git@github.com:wgdl666/wgUserCenter.git")
	put("go.mod", "module example.org/user\n")
	put("bizcode.go", "package user\nconst BizCodeInput int32 = 1201001\n")
	put("old.go", "package user\nimport f \"fmt\"\nfunc update()(string,error){\n return \"old\",\n f.Errorf(\"invalid\")\n}\n")
	git("add", ".")
	git("commit", "-qm", "base")
	return options{repo: repository(root), base: "HEAD"}, put, git
}

func expect(t *testing.T, o options, pass bool, want ...string) {
	t.Helper()
	var b bytes.Buffer
	e := check(o, &b)
	if pass != (e == nil) {
		t.Fatalf("unexpected outcome: %v\n%s", e, b.String())
	}
	for _, w := range want {
		if !strings.Contains(b.String(), w) {
			t.Fatalf("missing %q: %s %v", w, b.String(), e)
		}
	}
}

func TestServiceDiagnostics(t *testing.T) {
	o, _, git := fixture(t)
	o.service, o.head = "unregistered-repo", "missing-revision"
	if err := check(o, io.Discard); err == nil || !strings.Contains(err.Error(), `unregistered service "unregistered-repo"`) {
		t.Fatalf("expected service validation before revision lookup, got %v", err)
	}
	o.service, o.head = "", ""
	git("remote", "remove", "origin")
	err := check(o, io.Discard)
	var cause *exec.ExitError
	if !errors.As(err, &cause) || !strings.Contains(err.Error(), "git remote") || !strings.Contains(err.Error(), "-service") {
		t.Fatalf("expected the git error and manual override, got %v", err)
	}
	o.service = "wgUserCenter"
	expect(t, o, true, "wgUserCenter (12)")
}

// 仅第一次写入失败，防止最后一行汇总成功掩盖前面的复核提示丢失。
type failFirstWrite struct{ failed bool }

func (w *failFirstWrite) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestReportWriteFailure(t *testing.T) {
	o, put, git := fixture(t)
	checkWrite := func() {
		t.Helper()
		if err := check(o, &failFirstWrite{}); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("expected output error, got %v", err)
		}
	}
	checkWrite()
	put("review.go", "package user\nimport \"encoding/json\"\nfunc load() error { return json.Unmarshal(nil, nil) }\n")
	expect(t, o, true, "1 manual review")
	checkWrite()
	git("remote", "remove", "origin")
	o.registryOnly = true
	put(registryPath, `[{"service":"wgUserCenter","prefix":12}]`)
	expect(t, o, true, "1 unique service prefixes")
	checkWrite()
}

func TestStatementAndCandidate(t *testing.T) {
	o, put, git := fixture(t)
	expect(t, o, true)
	put("old.go", "package user\nimport f \"fmt\"\nfunc update()(string,error){\n return \"validate_input\",\n f.Errorf(\"invalid\")\n}\n")
	expect(t, o, false, "old.go:5", "fmt.Errorf")
	git("commit", "-qam", "change stage only")
	o.base, o.head = "HEAD^", "HEAD"
	put("old.go", "package user\n")
	expect(t, o, false, "old.go:5")
	o.head = ""
	expect(t, o, true)
	put("new.go", "package user\nimport b \"github.com/wgdl666/kangaroo/bizerr\"\nfunc load(err error)error{return b.Wrap(BizCodeInput,err,\"load\")}")
	expect(t, o, true)
	put("new.go", "package user\nimport \"errors\"\nfunc load()error{return errors.New(\"load\")}")
	expect(t, o, false, "new.go")
}

func TestRegisteredCodes(t *testing.T) {
	o, put, _ := fixture(t)
	for _, test := range []struct{ decl, why string }{
		{"const BizCodeOther int32=1201001", "duplicate code"},
		{"const BizCodeOther int32=1101002", "explicit int32"},
		{"const BizCodeOther int32=1200002", "explicit int32"},
		{"const BizCodeOther int32=1202000", "explicit int32"},
		{"const BizCodeOther int32=0", "explicit int32"},
		{"const BizCodeOther int32=iota", "explicit int32"},
	} {
		put("child/bizcode.go", "package child\n"+test.decl)
		expect(t, o, false, test.why)
	}
	put("child/bizcode.go", "package child\nconst BizCodeOther int32=1202001")
	put("bizcode.go", "package user\nconst BizCodeInput int32=1201002")
	expect(t, o, false, "keep published")
	put("bizcode.go", "package user")
	expect(t, o, false, "keep published")
}

func TestClassification(t *testing.T) {
	o, put, _ := fixture(t)
	for _, test := range []struct {
		body, why string
		pass      bool
	}{
		{"return b.New(1201001,\"oops\")", "literal business code", false},
		{"n:=int32(1201001);return b.New(n,\"oops\")", "literal business code", false},
		{"return b.New(BizCodeInput,err.Error())", "drops the cause", false},
		{"return b.Errorf(BizCodeInput,\"fail: %v\",err)", "drops the cause", false},
		{"return b.Wrap(BizCodeInput,err,\"load\")", "0 violation", true},
		{"return status.Error(3,\"bad\")", "status.Error", false},
		{"return errors.New(\"bad\")", "errors.New", false},
		{"//bizerr:control iterator termination\n return errors.New(\"stop\")", "control flow", true},
		{"if err:=json.Unmarshal(nil,nil);err!=nil{return err};return nil", "json.Unmarshal", true},
		{"return b.New(other.BizCodeMissing,\"oops\")", "undefined", false},
	} {
		put("service.go", "package user\nimport (b \"github.com/wgdl666/kangaroo/bizerr\";\"google.golang.org/grpc/status\";\"errors\";\"encoding/json\";\"example.org/user/other\")\nfunc load(err error)error{\n"+test.body+"\n}")
		expect(t, o, test.pass, test.why)
	}
}
func TestExclusionsAndFull(t *testing.T) {
	o, put, _ := fixture(t)
	for _, name := range []string{"file_test.go", "vendor/a.go", "pkg/third_party/a.go", "testdata/broken.go"} {
		put(name, "not go")
	}
	put("generated.go", "// Code generated by the schema compiler. DO NOT EDIT.\npackage user\nimport \"fmt\"\nvar e=fmt.Errorf(\"bad\")")
	expect(t, o, true)
	o.base = ""
	expect(t, o, false, "old.go:5", "1 violation")
}

func TestAliasesAndSDKSource(t *testing.T) {
	o, put, git := fixture(t)
	put("other.go", "package user\nconst otherCode=1201003\n")
	put("service.go", "package user\nimport (b \"github.com/wgdl666/kangaroo/bizerr\";\"errors\")\nfunc update()error {return b.New(otherCode,\"oops\")}\nfunc load()error{return (errors.New)(\"bad\")}\n")
	expect(t, o, false, "unregistered constant", "errors.New", "other.go:2: REVIEW")
	put("other.go", "package user\n")
	put("service.go", "package user\nimport (\"encoding/json\";\"strconv\")\nfunc f()string{return strconv.Itoa(1)}\nfunc x()error{\n e:=json.Unmarshal(nil,nil)\n e=other()\n return e\n}\n")
	expect(t, o, true, "0 manual review")
	git("add", ".")
	git("commit", "-qm", "base assignments")
	put("service.go", "package user\nimport (\"encoding/json\";\"strconv\")\nfunc f()string{return strconv.Itoa(1)}\nfunc x()error{\n e:=json.Unmarshal(nil,nil)\n e=json.Unmarshal(nil,nil)\n return e\n}\n")
	expect(t, o, true, "verify json.Unmarshal", "1 manual review")
}

func TestLocalConstantsAndProtocolLiterals(t *testing.T) {
	o, put, _ := fixture(t)
	put("defs/constants.go", "package defs\nconst Legacy=1201002")
	put("use.go", "package user\nimport (b \"github.com/wgdl666/kangaroo/bizerr\"; \"example.org/user/defs\";\"errors\")\nfunc f()error{makeErr:=errors.New;return makeErr(\"bad\")}\nfunc g()error{return b.New(defs.Legacy,\"bad\")}\nfunc readCode()string{return \"1201001\"}\n")
	expect(t, o, false, "errors.New", "unregistered constant Legacy", "literal protocol code 1201001")
}

func TestAssignmentOnlyChanges(t *testing.T) {
	o, put, git := fixture(t)
	src := "package user\nimport (b \"github.com/wgdl666/kangaroo/bizerr\";\"errors\")\n//line elsewhere.go:900\nfunc f()error{\n code:=BizCodeInput\n copyCode:=code\n return b.New(copyCode,\"bad\")\n}\nfunc g()error{\n makeErr:=localControl\n return makeErr(\"bad\")\n}\n"
	put("assignment.go", src)
	git("add", ".")
	git("commit", "-qm", "registered code")
	src = strings.Replace(src, "code:=BizCodeInput", "code:=int32(1301001)", 1)
	src = strings.Replace(src, "makeErr:=localControl", "makeErr:=errors.New", 1)
	put("assignment.go", src)
	expect(t, o, false, "assignment.go:7", "literal business code", "assignment.go:11", "errors.New", "2 violation")
}

func TestValueCopiesUseOriginalAssignment(t *testing.T) {
	o, put, git := fixture(t)
	src := "package user\nimport b \"github.com/wgdl666/kangaroo/bizerr\"\nfunc f()(error,error){\n code:=BizCodeInput\n saved:=code\n code=BizCodeInput\n return b.New(saved,\"bad\"),b.New(code,\"valid\")\n}\n"
	put("copy.go", src)
	git("add", ".")
	git("commit", "-qm", "copy")
	put("copy.go", strings.Replace(src, "code:=BizCodeInput", "code:=int32(1301001)", 1))
	expect(t, o, false, "literal business code", "1 violation")
}

func TestProtocolAssignmentsAndDatabaseErrors(t *testing.T) {
	o, put, _ := fixture(t)
	put("wire.go", "package user\nfunc write(){\n body[\"biz_code\"]=100002\n response.BizCode=1_201_002\n _=map[string]any{\"biz_code\":\"1201001\"}\n _=map[string]any{\"biz_code\":0,\"code\":404}\n}\n")
	expect(t, o, false, "wire.go:3", "wire.go:4", "wire.go:5", "3 violation")
	put("wire.go", "package user\nfunc f()error{_,err:=s.db.Exec(ctx,\"private SQL\");return err}\nfunc g()error{return rows.Err()}\nfunc h()error{return ctx.Err()}\nfunc k()any{return u.Query()}\n")
	expect(t, o, true, "verify Exec", "verify rows.Err", "2 manual review")
}

func TestOnlyProtocolKeyAndDatabaseAliasChange(t *testing.T) {
	o, put, git := fixture(t)
	src := `package user
func changed()error{
 resp.Code =
   int32(1201002)
 _=map[string]int{
  "code":
      (1201002),
 }
 _,dbErr:=s.db.Exec(ctx,"private SQL")
 err:=normalize(dbErr)
 return err
}
`
	put("wire.go", src)
	git("add", ".")
	git("commit", "-qm", "protocol base")
	src = strings.NewReplacer("resp.Code", "resp.BizCode", `"code"`, `"biz_code"`, "normalize(dbErr)", "dbErr").Replace(src)
	put("wire.go", src)
	expect(t, o, false, "wire.go:4: ERROR", "wire.go:7: ERROR", "wire.go:11: REVIEW", "verify Exec", "2 violation", "1 manual review")
}

func TestExplicitProtocolValues(t *testing.T) {
	o, put, _ := fixture(t)
	put("wire.go", `package user
func changed(){
 var bizCode int32=1201002
 m["biz_code"]=-1
 resp.BizCode=int32(1201000+2)
 resp.BizCode=int32(0)
 resp.BizCode=BizCodeInput
}
`)
	expect(t, o, false, "wire.go:3: ERROR", "wire.go:4: ERROR", "wire.go:5: ERROR", "3 violation")
}
