// SPDX-License-Identifier: MIT

package appframe

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// deep calls f under n more frames.
func deep(n int, f func()) {
	if n == 0 {
		f()
		return
	}
	deep(n-1, f)
}

// Inside is true within Call, at any depth, and false elsewhere: on the
// caller of Call before and after it, and on a goroutine that the code Call
// called started (a false negative: Shutdown then waits within its bound).
func TestInside(t *testing.T) {
	if Inside() {
		t.Fatal("Inside outside Call")
	}
	var in, inDeep bool
	Call(func() { in = Inside() })
	Call(func() { deep(2000, func() { inDeep = Inside() }) })
	if !in || !inDeep {
		t.Errorf("Inside within Call = %v, at 2000 frames' depth = %v; want true, true", in, inDeep)
	}
	in = false
	deep(500, func() { Call(func() { in = Inside() }) })
	if !in {
		t.Error("Inside within Call called 500 frames deep = false")
	}
	if Inside() {
		t.Error("Inside after Call returned")
	}
	other := make(chan bool)
	Call(func() { go func() { other <- Inside() }() })
	if <-other {
		t.Error("Inside on a goroutine started within Call")
	}
}

// TestCallNotInlined pins the frame Inside looks for: Call carries
// //go:noinline, and Inside finds it when the compiler inlines nothing
// (-gcflags=all=-l, in a child go test) as well as with its default
// inlining (TestInside).
func TestCallNotInlined(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "appframe.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "Call" || fd.Recv != nil {
			continue
		}
		found = true
		if fd.Doc == nil || !hasDirective(fd.Doc, "//go:noinline") {
			t.Error("Call has no //go:noinline directive")
		}
	}
	if !found {
		t.Fatal("no func Call in appframe.go")
	}
	if os.Getenv("APPFRAME_CHILD") != "" || testing.Short() {
		return
	}
	cmd := exec.Command("go", "test", "-count=1", "-gcflags=all=-l", "-run", "^TestInside$", ".")
	cmd.Env = append(os.Environ(), "APPFRAME_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("TestInside without inlining: %v\n%s", err, out)
	}
}

func hasDirective(g *ast.CommentGroup, d string) bool {
	for _, c := range g.List {
		if strings.TrimSpace(c.Text) == d {
			return true
		}
	}
	return false
}
