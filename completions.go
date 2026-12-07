package main

import (
	"encoding/json"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

func postfixCompletions(message lspMessage, documents map[string]lspDocument, imports workspaceImports) any {
	var params struct {
		Document lspDocument `json:"textDocument"`
		Position lspPosition `json:"position"`
	}
	if json.Unmarshal(message.Params, &params) != nil {
		return nil
	}
	path := fileURIPath(params.Document.URI)
	doc, ok := documents[path]
	if !ok || !strings.HasSuffix(path, ".go") {
		return nil
	}
	end, ok := offsetAt(doc.Text, params.Position)
	if !ok {
		return nil
	}
	lineStart := strings.LastIndexByte(doc.Text[:end], '\n') + 1
	before := doc.Text[lineStart:end]
	lineEnd := end
	for lineEnd < len(doc.Text) && doc.Text[lineEnd] != '\n' {
		lineEnd++
	}
	tail := strings.TrimSpace(doc.Text[end:lineEnd])
	if tail != "" && !strings.HasPrefix(tail, "//") {
		return nil
	}
	dot := strings.LastIndexByte(before, '.')
	if dot < 1 {
		return nil
	}
	prefix := before[dot+1:]
	if !strings.HasPrefix("iferr", prefix) && !strings.HasPrefix("range", prefix) {
		return nil
	}
	expression := strings.TrimSpace(before[:dot])
	start := lineStart + len(before[:dot]) - len(strings.TrimLeft(before[:dot], " \t"))
	if expression == "" {
		return nil
	}
	indent := doc.Text[lineStart:start]
	probe := doc
	probe.Text = doc.Text[:lineStart+dot+1] + "__zedGoPostfix" + doc.Text[end:]
	files := token.NewFileSet()
	active, _ := parseBuffer(files, path, probe)
	if active.ast == nil || active.ast.Name.Name == "_" {
		return nil
	}
	analysis := checkGoPackage(files, path, active, documents, imports)
	var items []map[string]any
	ast.PreorderStack(active.ast, nil, func(node ast.Node, stack []ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "__zedGoPostfix" ||
			files.PositionFor(selector.Pos(), false).Offset != start ||
			files.PositionFor(selector.Sel.Pos(), false).Offset != lineStart+dot+1 || len(stack) == 0 {
			return true
		}
		if _, ok := stack[len(stack)-1].(*ast.ExprStmt); !ok {
			return true
		}
		t := analysis.info.TypeOf(selector.X)
		if !usableSignatureType(t) {
			return false
		}
		span := lspRange{Start: positionAt(doc.Text, start), End: params.Position}
		makeItem := func(label, code string) map[string]any {
			return map[string]any{
				"label": label, "filterText": label, "kind": 15, "insertTextFormat": 2,
				"textEdit": map[string]any{"range": span, "newText": code},
			}
		}
		if id, ok := selector.X.(*ast.Ident); ok && types.Identical(t, builtinError) && strings.HasPrefix("iferr", prefix) {
			signature := enclosingSignature(analysis.info, stack)
			scope := analysis.pkg.Scope().Innermost(selector.Pos())
			im := newMethodImports(analysis, active)
			if scope != nil {
				if guard, ok := errorGuard(signature, id.Name, "", im.qualify, scope, selector.Pos()); ok && len(im.declarations) == 0 {
					guard = strings.ReplaceAll(guard, "\n", "\n"+indent)
					items = append(items, makeItem("iferr", guard+"$0"))
				}
			}
		}
		if strings.HasPrefix("range", prefix) {
			var binding string
			switch base := t.Underlying().(type) {
			case *types.Array, *types.Slice:
				binding = "_, ${1:item}"
			case *types.Pointer:
				if _, ok := base.Elem().Underlying().(*types.Array); ok {
					binding = "_, ${1:item}"
				}
			case *types.Map:
				binding = "${1:key}, ${2:value}"
			case *types.Chan:
				if base.Dir() != types.SendOnly {
					binding = "${1:item}"
				}
			case *types.Basic:
				if base.Info()&types.IsString != 0 {
					binding = "_, ${1:r}"
				}
			}
			if binding != "" {
				items = append(items, makeItem("range", "for "+binding+" := range "+snippetLiteral(expression)+" {\n"+indent+"\t$0\n"+indent+"}"))
			}
		}
		return false
	})
	return items
}

func snippetLiteral(text string) string {
	return strings.NewReplacer("\\", "\\\\", "$", "\\$", "}", "\\}").Replace(text)
}
