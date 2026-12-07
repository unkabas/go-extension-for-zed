package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

type interfaceCandidate struct {
	expr     ast.Expr
	expected types.Type
}

func interfaceCandidates(analysis *goAnalysis) []interfaceCandidate {
	var candidates []interfaceCandidate
	info := analysis.info
	add := func(expr ast.Expr, expected types.Type) {
		if expected != nil {
			if iface, ok := expected.Underlying().(*types.Interface); ok && iface.IsMethodSet() && iface.NumMethods() > 0 {
				candidates = append(candidates, interfaceCandidate{expr, expected})
			}
		}
	}

	ast.PreorderStack(analysis.active.ast, nil, func(node ast.Node, stack []ast.Node) bool {
		switch node := node.(type) {
		case *ast.ReturnStmt:
			signature := enclosingSignature(info, stack)
			if signature != nil && signature.Results().Len() == len(node.Results) {
				for i, expr := range node.Results {
					add(expr, signature.Results().At(i).Type())
				}
			}
		case *ast.ValueSpec:
			if node.Type != nil && len(node.Names) == len(node.Values) {
				for _, expr := range node.Values {
					add(expr, info.TypeOf(node.Type))
				}
			}
		case *ast.AssignStmt:
			if node.Tok == token.ASSIGN && len(node.Lhs) == len(node.Rhs) {
				for i, expr := range node.Rhs {
					add(expr, info.TypeOf(node.Lhs[i]))
				}
			}
		case *ast.CallExpr:
			switch callee := info.Types[node.Fun]; {
			case callee.IsType() && len(node.Args) == 1:
				add(node.Args[0], callee.Type)
			case callee.Type != nil:
				if signature, ok := callee.Type.Underlying().(*types.Signature); ok {
					addCallArguments(node, signature, add)
				}
			}
		case *ast.SendStmt:
			if t := info.TypeOf(node.Chan); t != nil {
				if channel, ok := t.Underlying().(*types.Chan); ok {
					add(node.Value, channel.Elem())
				}
			}
		case *ast.CompositeLit:
			addLiteralElements(node, info, add)
		}
		return true
	})
	return candidates
}

func enclosingSignature(info *types.Info, stack []ast.Node) *types.Signature {
	for i := len(stack) - 1; i >= 0; i-- {
		switch node := stack[i].(type) {
		case *ast.FuncDecl:
			if obj := info.Defs[node.Name]; obj != nil {
				signature, _ := obj.Type().(*types.Signature)
				return signature
			}
			return nil
		case *ast.FuncLit:
			signature, _ := info.TypeOf(node.Type).(*types.Signature)
			return signature
		}
	}
	return nil
}

func addCallArguments(call *ast.CallExpr, signature *types.Signature, add func(ast.Expr, types.Type)) {
	count := signature.Params().Len()
	for i, arg := range call.Args {
		if signature.Variadic() && i >= count-1 && !call.Ellipsis.IsValid() {
			if slice, ok := signature.Params().At(count - 1).Type().(*types.Slice); ok {
				add(arg, slice.Elem())
			}
		} else if i < count {
			add(arg, signature.Params().At(i).Type())
		}
	}
}

func addLiteralElements(literal *ast.CompositeLit, info *types.Info, add func(ast.Expr, types.Type)) {
	t := info.TypeOf(literal)
	if t == nil {
		return
	}
	for i, expr := range literal.Elts {
		keyValue, keyed := expr.(*ast.KeyValueExpr)
		value := expr
		if keyed {
			value = keyValue.Value
		}
		switch t := t.Underlying().(type) {
		case *types.Struct:
			if keyed {
				if name, ok := keyValue.Key.(*ast.Ident); ok {
					if field, ok := info.Uses[name].(*types.Var); ok {
						add(value, field.Type())
					}
				}
			} else if i < t.NumFields() {
				add(value, t.Field(i).Type())
			}
		case *types.Array:
			add(value, t.Elem())
		case *types.Slice:
			add(value, t.Elem())
		case *types.Map:
			if keyed {
				add(keyValue.Key, t.Key())
				add(value, t.Elem())
			}
		}
	}
}

func implementInterfaces(analysis *goAnalysis) []goAction {
	var actions []goAction
	for _, candidate := range interfaceCandidates(analysis) {
		if action, ok := implementInterface(analysis, candidate); ok {
			actions = append(actions, action)
		}
	}
	return actions
}

func implementInterface(analysis *goAnalysis, candidate interfaceCandidate) (goAction, bool) {
	var action goAction
	actual := analysis.info.TypeOf(candidate.expr)
	named, isPointer, target := receiverDeclaration(analysis, actual)
	if named == nil || types.Implements(actual, candidate.expected.Underlying().(*types.Interface)) {
		return action, false
	}

	receiver := named.Obj().Name()
	if isPointer {
		receiver = "*" + receiver
	}
	imports := newMethodImports(analysis, target)
	if analysis.pkg.Scope().Lookup("panic") != nil || imports.occupied["panic"] {
		return action, false
	}
	// Keep the builtin available to the placeholder body even if a method's
	// signature names a parameter panic.
	imports.occupied["panic"] = true
	iface := candidate.expected.Underlying().(*types.Interface)
	methodSet := types.NewMethodSet(actual)
	var stubs, missing []string
	for i := 0; i < iface.NumMethods(); i++ {
		method := iface.Method(i)
		if selection := methodSet.Lookup(method.Pkg(), method.Name()); selection != nil {
			if !types.Identical(selection.Obj().Type(), method.Type()) {
				return action, false
			}
			continue
		}
		if !method.Exported() && method.Pkg() != analysis.pkg {
			return action, false
		}
		// A member on the value or pointer can prevent a new declaration with this name.
		if member, index, _ := types.LookupFieldOrMethod(named, true, analysis.pkg, method.Name()); member != nil || index != nil {
			return action, false
		}
		signature := method.Type().(*types.Signature)
		if !signatureAccessible(signature, analysis.pkg) {
			return action, false
		}
		// Parameter names can shadow a receiver name. An unnamed receiver is valid Go.
		sig := strings.TrimPrefix(types.TypeString(stubSignature(signature), imports.qualify), "func")
		missing = append(missing, method.Name()+sig)
		stubs = append(stubs, fmt.Sprintf("func (%s) %s%s {\n\tpanic(%s)\n}\n",
			receiver, method.Name(), sig, strconv.Quote("TODO: implement "+method.Name())))
	}
	if imports.unavailable || len(stubs) == 0 {
		return action, false
	}
	insert, _ := appendCode(target, strings.Join(stubs, "\n"))
	interfaceName := types.TypeString(candidate.expected, func(pkg *types.Package) string {
		if pkg == analysis.pkg {
			return ""
		}
		return pkg.Name()
	})
	action = goAction{
		commandID: implementInterfaceCommand,
		title:     "Implement " + interfaceName + " on " + receiver,
		detail:    "Missing methods:\n" + strings.Join(missing, "\n"),
		span:      analysis.active.span(analysis.files, candidate.expr),
		uri:       target.doc.URI,
		inserts:   []textInsert{insert},
		quickFix:  true,
	}
	if len(imports.declarations) > 0 {
		action.inserts = append(action.inserts, insertImports(analysis.files, target, imports.declarations))
	}
	return action, true
}

func receiverDeclaration(analysis *goAnalysis, actual types.Type) (*types.Named, bool, goBuffer) {
	if actual == nil {
		return nil, false, goBuffer{}
	}
	base := types.Unalias(actual)
	pointer, isPointer := base.(*types.Pointer)
	if isPointer {
		base = types.Unalias(pointer.Elem())
	}
	named, ok := base.(*types.Named)
	if !ok || named.Obj().Pkg() != analysis.pkg || named.Obj().Parent() != analysis.pkg.Scope() || named.TypeParams().Len() != 0 {
		return nil, false, goBuffer{}
	}
	switch t := named.Underlying().(type) {
	case *types.Interface, *types.Pointer:
		return nil, false, goBuffer{}
	case *types.Basic:
		if t.Kind() == types.UnsafePointer {
			return nil, false, goBuffer{}
		}
	}
	target := analysis.buffers[analysis.files.PositionFor(named.Obj().Pos(), false).Filename]
	if target.ast == nil {
		return nil, false, goBuffer{}
	}
	return named, isPointer, target
}

func stubSignature(signature *types.Signature) *types.Signature {
	params := unshadowPanic(signature.Params())
	results := unshadowPanic(signature.Results())
	return types.NewSignatureType(nil, nil, nil, params, results, signature.Variadic())
}

func unshadowPanic(tuple *types.Tuple) *types.Tuple {
	vars := make([]*types.Var, tuple.Len())
	for i := range vars {
		v := tuple.At(i)
		if v.Name() == "panic" {
			v = types.NewVar(v.Pos(), v.Pkg(), "_", v.Type())
		}
		vars[i] = v
	}
	return types.NewTuple(vars...)
}

func signatureAccessible(t types.Type, pkg *types.Package) bool {
	switch t := t.(type) {
	case *types.Named:
		return accessibleTypeName(t.Obj(), pkg) && accessibleTypeArgs(t.TypeArgs(), pkg)
	case *types.Alias:
		return accessibleTypeName(t.Obj(), pkg) && accessibleTypeArgs(t.TypeArgs(), pkg)
	case *types.TypeParam:
		return false
	case *types.Signature:
		return signatureAccessible(t.Params(), pkg) && signatureAccessible(t.Results(), pkg)
	case *types.Tuple:
		for i := 0; i < t.Len(); i++ {
			if !signatureAccessible(t.At(i).Type(), pkg) {
				return false
			}
		}
	case *types.Pointer:
		return signatureAccessible(t.Elem(), pkg)
	case *types.Slice:
		return signatureAccessible(t.Elem(), pkg)
	case *types.Array:
		return signatureAccessible(t.Elem(), pkg)
	case *types.Chan:
		return signatureAccessible(t.Elem(), pkg)
	case *types.Map:
		return signatureAccessible(t.Key(), pkg) && signatureAccessible(t.Elem(), pkg)
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			field := t.Field(i)
			if !accessibleObject(field, pkg) || !signatureAccessible(field.Type(), pkg) {
				return false
			}
		}
	case *types.Interface:
		for i := 0; i < t.NumMethods(); i++ {
			method := t.Method(i)
			if !accessibleObject(method, pkg) || !signatureAccessible(method.Type(), pkg) {
				return false
			}
		}
		for i := 0; i < t.NumEmbeddeds(); i++ {
			if !signatureAccessible(t.EmbeddedType(i), pkg) {
				return false
			}
		}
	case *types.Basic:
		return t.Kind() != types.Invalid
	}
	return true
}

func accessibleTypeArgs(args *types.TypeList, pkg *types.Package) bool {
	for i := 0; i < args.Len(); i++ {
		if !signatureAccessible(args.At(i), pkg) {
			return false
		}
	}
	return true
}

func accessibleTypeName(name *types.TypeName, pkg *types.Package) bool {
	return accessibleObject(name, pkg) && (name.Pkg() == nil || name.Parent() == name.Pkg().Scope())
}

func accessibleObject(obj types.Object, pkg *types.Package) bool {
	return obj.Pkg() == nil || obj.Pkg() == pkg || obj.Exported()
}

type methodImports struct {
	pkg          *types.Package
	names        map[string]string
	occupied     map[string]bool
	declarations []string
	unavailable  bool
}

func newMethodImports(analysis *goAnalysis, buffer goBuffer) *methodImports {
	imports := &methodImports{pkg: analysis.pkg, names: make(map[string]string), occupied: make(map[string]bool)}
	if buffer.ast == nil {
		return imports
	}
	for _, spec := range buffer.ast.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		} else if obj := analysis.info.Implicits[spec]; obj != nil {
			name = obj.Name()
		}
		imports.names[path] = name
		imports.occupied[name] = true
	}
	return imports
}

func (imports *methodImports) qualify(other *types.Package) string {
	if other == imports.pkg {
		return ""
	}
	path := other.Path()
	if name, exists := imports.names[path]; exists {
		if name == "_" || name == "." || name == "" {
			imports.unavailable = true
		}
		return name
	}
	name := other.Name()
	for i := 2; imports.occupied[name] || imports.pkg.Scope().Lookup(name) != nil || types.Universe.Lookup(name) != nil; i++ {
		name = other.Name() + strconv.Itoa(i)
	}
	spec := strconv.Quote(path)
	if name != other.Name() {
		spec = name + " " + spec
	}
	imports.names[path] = name
	imports.occupied[name] = true
	imports.declarations = append(imports.declarations, "import "+spec)
	return name
}
