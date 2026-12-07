package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"strconv"
	"strings"
)

func draftingActions(analysis *goAnalysis, open bool) []goAction {
	var actions []goAction
	ast.PreorderStack(analysis.active.ast, nil, func(node ast.Node, stack []ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			ident, ok := ast.Unparen(node.Fun).(*ast.Ident)
			if !ok || !missingDeclaration(analysis, ident) {
				return true
			}
			results, ok := missingMethodResults(analysis.info, node, stack)
			if !ok {
				return true
			}
			signature := missingMethodSignature(analysis.info, node, results)
			if signature == nil || !signatureAccessible(signature, analysis.pkg) {
				return true
			}
			imports := newMethodImports(analysis, analysis.active)
			if analysis.pkg.Scope().Lookup("panic") != nil || imports.occupied["panic"] {
				return true
			}
			sig := strings.TrimPrefix(types.TypeString(signature, imports.qualify), "func")
			if !imports.unavailable {
				code := fmt.Sprintf("func %s%s {\n\tpanic(%s)\n}\n", ident.Name, sig, strconv.Quote("TODO: implement "+ident.Name))
				actions = append(actions, declarationAction(analysis, ident, "Create function "+ident.Name, ident.Name+sig, code, imports, open, 1))
			}
		case *ast.CompositeLit:
			ident, ok := node.Type.(*ast.Ident)
			if !ok || !missingDeclaration(analysis, ident) || len(node.Elts) == 0 {
				return true
			}
			imports := newMethodImports(analysis, analysis.active)
			var fields strings.Builder
			seen := make(map[string]bool)
			for _, element := range node.Elts {
				value, ok := element.(*ast.KeyValueExpr)
				if !ok {
					return true
				}
				key, ok := value.Key.(*ast.Ident)
				if !ok || key.Name == "_" || seen[key.Name] {
					return true
				}
				seen[key.Name] = true
				t := expressionType(analysis, value.Value)
				if !usableSignatureType(t) || !signatureAccessible(t, analysis.pkg) {
					return true
				}
				fmt.Fprintf(&fields, "\t%s %s\n", key.Name, types.TypeString(t, imports.qualify))
			}
			if !imports.unavailable {
				code := "type " + ident.Name + " struct {\n" + fields.String() + "}\n"
				actions = append(actions, declarationAction(analysis, ident, "Create struct "+ident.Name, strings.TrimSpace(code), code, imports, open, 0))
			}
		}
		return true
	})
	return actions
}

func missingDeclaration(analysis *goAnalysis, name *ast.Ident) bool {
	return name.Name != "_" && name.Name != "init" && analysis.info.ObjectOf(name) == nil &&
		analysis.pkg.Scope().Lookup(name.Name) == nil && types.Universe.Lookup(name.Name) == nil
}

func expressionType(analysis *goAnalysis, expr ast.Expr) types.Type {
	if t := types.Default(analysis.info.TypeOf(expr)); usableSignatureType(t) {
		return t
	}
	start := analysis.files.PositionFor(expr.Pos(), false).Offset
	end := analysis.files.PositionFor(expr.End(), false).Offset
	text := analysis.active.doc.Text[start:end]
	value, err := types.Eval(analysis.files, analysis.pkg, expr.Pos(), text)
	if err != nil || !value.IsValue() {
		return nil
	}
	return types.Default(value.Type)
}

func declarationAction(analysis *goAnalysis, anchor ast.Node, title, detail, code string, imports *methodImports, open bool, cursorLine int) goAction {
	edits, position := appendDeclaration(analysis.files, analysis.active, imports.declarations, code)
	action := goAction{commandID: draftCommand, title: title, detail: detail,
		span: analysis.active.span(analysis.files, anchor), uri: analysis.active.doc.URI, edits: edits, quickFix: true}
	if open {
		position.Line += cursorLine
		if cursorLine > 0 {
			position.Character = 1
		}
		action.open = &goLocation{action.uri, position}
	}
	return action
}
