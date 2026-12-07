package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

var builtinError = types.Universe.Lookup("error").Type()

func errorActions(analysis *goAnalysis, open bool) []goAction {
	var actions []goAction
	ast.PreorderStack(analysis.active.ast, nil, func(node ast.Node, stack []ast.Node) bool {
		signature := enclosingSignature(analysis.info, stack)
		if signature == nil || signature.Results().Len() == 0 ||
			!types.Identical(signature.Results().At(signature.Results().Len()-1).Type(), builtinError) {
			return true
		}
		switch node := node.(type) {
		case *ast.AssignStmt:
			if len(stack) > 0 {
				if _, ok := stack[len(stack)-1].(*ast.BlockStmt); ok {
					if action, ok := handleError(analysis, node, signature); ok {
						actions = append(actions, action)
					}
				}
			}
		case *ast.ReturnStmt:
			if len(node.Results) != signature.Results().Len() {
				return true
			}
			last := ast.Unparen(node.Results[len(node.Results)-1])
			if id, ok := last.(*ast.Ident); ok && id.Name != "nil" && types.Identical(analysis.info.TypeOf(id), builtinError) &&
				checkedError(analysis.info, id, node, stack) {
				actions = append(actions, wrapError(analysis, id, open)...)
			}
		}
		return true
	})
	return actions
}

func handleError(analysis *goAnalysis, stmt *ast.AssignStmt, signature *types.Signature) (goAction, bool) {
	if stmt.Tok != token.DEFINE || len(stmt.Rhs) != 1 || len(stmt.Lhs) == 0 {
		return goAction{}, false
	}
	index := len(stmt.Lhs) - 1
	blank, ok := stmt.Lhs[index].(*ast.Ident)
	if !ok || blank.Name != "_" {
		return goAction{}, false
	}
	tuple, ok := analysis.info.TypeOf(stmt.Rhs[0]).(*types.Tuple)
	if !ok || tuple.Len() != len(stmt.Lhs) || !types.Identical(tuple.At(index).Type(), builtinError) {
		return goAction{}, false
	}
	text := analysis.active.doc.Text
	start := analysis.files.PositionFor(stmt.Pos(), false).Offset
	end := analysis.files.PositionFor(stmt.End(), false).Offset
	lineStart := strings.LastIndexByte(text[:start], '\n') + 1
	indent := text[lineStart:start]
	if strings.TrimSpace(indent) != "" {
		return goAction{}, false
	}
	lineEnd := len(text)
	if n := strings.IndexByte(text[end:], '\n'); n >= 0 {
		lineEnd = end + n
	}
	tail := strings.TrimSpace(text[end:lineEnd])
	if tail != "" && !strings.HasPrefix(tail, "//") {
		return goAction{}, false
	}

	scope := analysis.pkg.Scope().Innermost(stmt.Pos())
	if scope == nil {
		return goAction{}, false
	}
	name := "err"
	for i := 2; ; i++ {
		_, existing := scope.LookupParent(name, stmt.End())
		if existing == nil {
			break
		}
		name = "err" + strconv.Itoa(i)
	}

	imports := newMethodImports(analysis, analysis.active)
	statement, ok := errorGuard(signature, name, indent, imports.qualify, scope, stmt.End())
	if !ok || imports.unavailable {
		return goAction{}, false
	}
	edits := []goTextEdit{
		{analysis.active.span(analysis.files, blank), name},
		insertText(positionAt(text, lineEnd), "\n"+statement),
	}
	if len(imports.declarations) > 0 {
		edits = append(edits, insertImports(analysis.files, analysis.active, imports.declarations))
	}
	return goAction{commandID: errorCommand, title: "Handle error", detail: strings.TrimSpace(statement),
		span: analysis.active.span(analysis.files, blank), uri: analysis.active.doc.URI, edits: edits, quickFix: true}, true
}

func errorGuard(signature *types.Signature, name, indent string, qualifier types.Qualifier, scope *types.Scope, pos token.Pos) (string, bool) {
	if signature == nil || signature.Results().Len() == 0 ||
		!types.Identical(signature.Results().At(signature.Results().Len()-1).Type(), builtinError) ||
		!availableBuiltin(scope, pos, "nil") {
		return "", false
	}
	values := make([]string, 0, signature.Results().Len())
	for i := 0; i < signature.Results().Len()-1; i++ {
		t := signature.Results().At(i).Type()
		if _, ok := types.Unalias(t).(*types.TypeParam); ok {
			if !availableBuiltin(scope, pos, "new") {
				return "", false
			}
			values = append(values, "*new("+types.TypeString(t, qualifier)+")")
			continue
		}
		switch kind := t.Underlying().(type) {
		case *types.Basic:
			switch {
			case kind.Info()&types.IsBoolean != 0:
				if !availableBuiltin(scope, pos, "false") {
					return "", false
				}
				values = append(values, "false")
			case kind.Info()&types.IsString != 0:
				values = append(values, `""`)
			case kind.Info()&types.IsNumeric != 0:
				values = append(values, "0")
			case kind.Kind() == types.UnsafePointer:
				values = append(values, "nil")
			default:
				return "", false
			}
		case *types.Struct, *types.Array:
			values = append(values, types.TypeString(t, qualifier)+"{}")
		case *types.Pointer, *types.Interface, *types.Signature, *types.Slice, *types.Chan, *types.Map:
			values = append(values, "nil")
		default:
			return "", false
		}
	}
	values = append(values, name)
	return indent + "if " + name + " != nil {\n" + indent + "\treturn " + strings.Join(values, ", ") + "\n" + indent + "}", true
}

func availableBuiltin(scope *types.Scope, pos token.Pos, name string) bool {
	_, object := scope.LookupParent(name, pos)
	return object == types.Universe.Lookup(name)
}

func checkedError(info *types.Info, errName *ast.Ident, ret *ast.ReturnStmt, stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	block, ok := stack[len(stack)-1].(*ast.BlockStmt)
	if !ok || len(block.List) == 0 || block.List[0] != ret {
		return false
	}
	check, ok := stack[len(stack)-2].(*ast.IfStmt)
	if !ok || check.Body != block {
		return false
	}
	comparison, ok := ast.Unparen(check.Cond).(*ast.BinaryExpr)
	if !ok || comparison.Op != token.NEQ {
		return false
	}
	left, l := ast.Unparen(comparison.X).(*ast.Ident)
	right, r := ast.Unparen(comparison.Y).(*ast.Ident)
	if !l || !r {
		return false
	}
	errObject := info.ObjectOf(errName)
	leftObject, rightObject := info.ObjectOf(left), info.ObjectOf(right)
	nilObject := types.Universe.Lookup("nil")
	return leftObject == errObject && rightObject == nilObject || rightObject == errObject && leftObject == nilObject
}

func wrapError(analysis *goAnalysis, id *ast.Ident, open bool) []goAction {
	imports := newMethodImports(analysis, analysis.active)
	pkgName := imports.qualify(types.NewPackage("fmt", "fmt"))
	if imports.unavailable {
		return nil
	}
	if scope := analysis.pkg.Scope().Innermost(id.Pos()); scope != nil {
		_, object := scope.LookupParent(pkgName, id.Pos())
		if object != nil {
			pkgName, ok := object.(*types.PkgName)
			if !ok || pkgName.Imported().Path() != "fmt" {
				return nil
			}
		}
	}
	span := analysis.active.span(analysis.files, id)
	prefix := pkgName + `.Errorf("`
	expr := prefix + "add context: %w\", " + id.Name + ")"
	action := goAction{commandID: errorCommand, title: "Wrap error", detail: expr,
		span: span, uri: analysis.active.doc.URI, edits: []goTextEdit{{span, expr}}, quickFix: true}
	position := span.Start
	if len(imports.declarations) > 0 {
		importEdit := insertImports(analysis.files, analysis.active, imports.declarations)
		action.edits = append(action.edits, importEdit)
		position.Line += strings.Count(importEdit.text, "\n")
	}
	if open {
		position.Character += positionAt(prefix, len(prefix)).Character
		action.open = &goLocation{action.uri, position}
	}
	return []goAction{action}
}
