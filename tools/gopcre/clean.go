//go:build ignore

// Discard redundant transfers emitted for C switch labels. Only remove
// control-flow statements where the preceding statement always transfers
// control, and retain every goto target.
package main

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
)

// Only an unlabelled break targeting this exact loop/switch permits
// fall-through. The translation uses gotos for non-local transfers.
func hasBreak(b *ast.BlockStmt) bool {
	found := false
	ast.Inspect(b, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ForStmt, *ast.SwitchStmt, *ast.RangeStmt:
			return false
		case *ast.BranchStmt:
			if node.Tok == token.BREAK {
				found = true
			}
		}
		return !found
	})
	return found
}
func exits(s ast.Stmt) bool {
	switch n := s.(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ForStmt:
		return n.Cond == nil && !hasBreak(n.Body)
	case *ast.SwitchStmt:
		if hasBreak(n.Body) {
			return false
		}
		def := false
		for _, item := range n.Body.List {
			c := item.(*ast.CaseClause)
			if c.List == nil {
				def = true
			}
			if len(c.Body) == 0 || !exits(c.Body[len(c.Body)-1]) {
				return false
			}
		}
		return def
	case *ast.LabeledStmt:
		return exits(n.Stmt)
	case *ast.BlockStmt:
		return len(n.List) > 0 && exits(n.List[len(n.List)-1])
	case *ast.IfStmt:
		return n.Else != nil && exits(n.Else) && exits(n.Body)
	}
	return false
}
func filter(list []ast.Stmt) []ast.Stmt {
	out := list[:0]
	for _, s := range list {
		if _, ok := s.(*ast.EmptyStmt); ok {
			continue
		}
		if len(out) > 0 && exits(out[len(out)-1]) {
			switch s.(type) {
			case *ast.ReturnStmt, *ast.BranchStmt:
				continue
			}
		}
		out = append(out, s)
	}
	return out
}
func main() {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, os.Args[len(os.Args)-1], nil, parser.ParseComments)
	if err != nil {
		panic(err)
	}
	for round := 0; round < 4; round++ {
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BlockStmt:
				x.List = filter(x.List)
			case *ast.CaseClause:
				x.Body = filter(x.Body)
			}
			return true
		})
		for _, d := range file.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			used := map[string]bool{}
			ast.Inspect(f, func(n ast.Node) bool {
				if b, ok := n.(*ast.BranchStmt); ok && b.Label != nil {
					used[b.Label.Name] = true
				}
				return true
			})
			drop := func(xs []ast.Stmt) {
				for i, s := range xs {
					if l, ok := s.(*ast.LabeledStmt); ok && !used[l.Label.Name] {
						xs[i] = l.Stmt
					}
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BlockStmt:
					drop(x.List)
				case *ast.CaseClause:
					drop(x.Body)
				}
				return true
			})
		}
	}
	var buf bytes.Buffer
	if err = format.Node(&buf, fset, file); err != nil {
		panic(err)
	}
	if err = os.WriteFile(os.Args[len(os.Args)-1], buf.Bytes(), 0644); err != nil {
		panic(err)
	}
}
