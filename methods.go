package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

func createMethodActions(analysis *goAnalysis, open bool) []goAction {
	var actions []goAction
	ast.PreorderStack(analysis.active.ast, nil, func(node ast.Node, stack []ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || selector.Sel.Name == "_" || analysis.info.Types[selector.X].IsType() {
			return true
		}
		actual := analysis.info.TypeOf(selector.X)
		named, pointer, target := receiverDeclaration(analysis, actual)
		if named == nil {
			return true
		}
		if member, index, _ := types.LookupFieldOrMethod(named, true, analysis.pkg, selector.Sel.Name); member != nil || index != nil {
			return true
		}
		results, ok := missingMethodResults(analysis.info, call, stack)
		if !ok {
			return true
		}
		signature := missingMethodSignature(analysis.info, call, results)
		if signature == nil || !signatureAccessible(signature, analysis.pkg) {
			return true
		}
		imports := newMethodImports(analysis, target)
		if analysis.pkg.Scope().Lookup("panic") != nil || imports.occupied["panic"] {
			return true
		}
		sig := strings.TrimPrefix(types.TypeString(signature, imports.qualify), "func")
		if imports.unavailable {
			return true
		}

		receiverName := uniqueParameter("recv", signature.Params())
		receiverType := named.Obj().Name()
		if pointer {
			receiverType = "*" + receiverType
		}
		code := fmt.Sprintf("func (%s %s) %s%s {\n\tpanic(%s)\n}\n",
			receiverName, receiverType, selector.Sel.Name, sig, strconv.Quote("TODO: implement "+selector.Sel.Name))
		edits, pos := appendDeclaration(analysis.files, target, imports.declarations, code)
		action := goAction{
			commandID: createMethodCommand, title: "Create " + selector.Sel.Name + " on " + named.Obj().Name(),
			detail: selector.Sel.Name + sig, span: analysis.active.span(analysis.files, selector.Sel),
			uri: target.doc.URI, inserts: edits, quickFix: true,
		}
		if open {
			action.open = &goLocation{action.uri, lspPosition{Line: pos.Line + 1, Character: 1}}
		}
		actions = append(actions, action)
		return true
	})
	return actions
}

func missingMethodResults(info *types.Info, call *ast.CallExpr, stack []ast.Node) ([]types.Type, bool) {
	for len(stack) > 0 {
		if _, parens := stack[len(stack)-1].(*ast.ParenExpr); !parens {
			break
		}
		stack = stack[:len(stack)-1]
	}
	if len(stack) == 0 {
		return nil, false
	}
	parent := stack[len(stack)-1]
	switch parent := parent.(type) {
	case *ast.ExprStmt, *ast.GoStmt, *ast.DeferStmt:
		return nil, true
	case *ast.ReturnStmt:
		signature := enclosingSignature(info, stack[:len(stack)-1])
		if signature == nil {
			return nil, false
		}
		return expectedCallResults(call, parent.Results, signature.Results())
	case *ast.ValueSpec:
		if parent.Type == nil {
			return nil, false
		}
		if len(parent.Values) == 1 && ast.Unparen(parent.Values[0]) == call {
			results := make([]types.Type, len(parent.Names))
			for i := range results {
				results[i] = info.TypeOf(parent.Type)
			}
			return results, true
		}
		if slices.ContainsFunc(parent.Values, func(expr ast.Expr) bool { return ast.Unparen(expr) == call }) && len(parent.Values) == len(parent.Names) {
			return []types.Type{info.TypeOf(parent.Type)}, true
		}
	case *ast.AssignStmt:
		if (parent.Tok != token.ASSIGN && parent.Tok != token.DEFINE) || len(parent.Rhs) != 1 || ast.Unparen(parent.Rhs[0]) != call {
			return nil, false
		}
		results := make([]types.Type, len(parent.Lhs))
		for i, lhs := range parent.Lhs {
			results[i] = info.TypeOf(lhs)
			if id, ok := lhs.(*ast.Ident); ok && results[i] == nil {
				if obj := info.ObjectOf(id); obj != nil {
					results[i] = obj.Type()
				}
			}
		}
		if parent.Tok == token.DEFINE {
			inferForwardedResults(info, stack, parent, results)
		}
		return results, true
	case *ast.CallExpr:
		if signature, ok := info.TypeOf(parent.Fun).(*types.Signature); ok && !signature.Variadic() {
			return expectedCallResults(call, parent.Args, signature.Params())
		}
	}
	return nil, false
}

// A short declaration followed immediately by a return can get its types from
// the enclosing function signature when the return forwards the same variables.
func inferForwardedResults(info *types.Info, stack []ast.Node, assignment *ast.AssignStmt, results []types.Type) {
	if len(stack) < 2 {
		return
	}
	block, ok := stack[len(stack)-2].(*ast.BlockStmt)
	if !ok {
		return
	}
	index := slices.Index(block.List, ast.Stmt(assignment))
	if index < 0 || index+1 == len(block.List) {
		return
	}
	ret, ok := block.List[index+1].(*ast.ReturnStmt)
	signature := enclosingSignature(info, stack)
	if !ok || signature == nil || len(ret.Results) != len(results) || signature.Results().Len() != len(results) {
		return
	}
	for i, lhs := range assignment.Lhs {
		left, l := lhs.(*ast.Ident)
		right, r := ast.Unparen(ret.Results[i]).(*ast.Ident)
		if !l || !r || left.Name != right.Name || left.Name == "_" {
			return
		}
	}
	for i, result := range results {
		if !usableSignatureType(result) {
			results[i] = signature.Results().At(i).Type()
		}
	}
}

func expectedCallResults(call *ast.CallExpr, expressions []ast.Expr, expected *types.Tuple) ([]types.Type, bool) {
	if expected.Len() == 0 {
		return nil, false
	}
	if len(expressions) == 1 && ast.Unparen(expressions[0]) == call {
		results := make([]types.Type, expected.Len())
		for i := range results {
			results[i] = expected.At(i).Type()
		}
		return results, true
	}
	if len(expressions) == expected.Len() {
		for i, expr := range expressions {
			if ast.Unparen(expr) == call {
				return []types.Type{expected.At(i).Type()}, true
			}
		}
	}
	return nil, false
}

func usableSignatureType(t types.Type) bool {
	return t != nil && t != types.Typ[types.Invalid] && t != types.Typ[types.UntypedNil]
}

func missingMethodSignature(info *types.Info, call *ast.CallExpr, output []types.Type) *types.Signature {
	params := make([]*types.Var, 0, len(call.Args))
	variadic := call.Ellipsis.IsValid()
	for i, arg := range call.Args {
		t := types.Default(info.TypeOf(arg))
		if !usableSignatureType(t) {
			return nil
		}
		if variadic && i == len(call.Args)-1 {
			slice, ok := t.Underlying().(*types.Slice)
			if !ok {
				return nil
			}
			t = types.NewSlice(slice.Elem())
		}
		name := "arg" + strconv.Itoa(i+1)
		if id, ok := ast.Unparen(arg).(*ast.Ident); ok && id.Name != "panic" && id.Name != "_" {
			if obj := info.ObjectOf(id); obj != nil && obj.Pkg() != nil {
				name = id.Name
			}
		}
		params = append(params, types.NewParam(token.NoPos, nil, uniqueParameter(name, types.NewTuple(params...)), t))
	}
	results := make([]*types.Var, len(output))
	for i, t := range output {
		if !usableSignatureType(t) {
			return nil
		}
		results[i] = types.NewParam(token.NoPos, nil, "", t)
	}
	return types.NewSignatureType(nil, nil, nil, types.NewTuple(params...), types.NewTuple(results...), variadic)
}

func uniqueParameter(name string, params *types.Tuple) string {
	for number, candidate := 2, name; ; number, candidate = number+1, name+strconv.Itoa(number) {
		found := false
		for i := 0; i < params.Len(); i++ {
			found = found || params.At(i).Name() == candidate
		}
		if !found {
			return candidate
		}
	}
}
