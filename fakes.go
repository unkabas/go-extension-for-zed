package main

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func fakeActions(analysis *goAnalysis, documents map[string]lspDocument, options clientOptions) []goAction {
	path := fileURIPath(analysis.active.doc.URI)
	if strings.HasSuffix(path, "_test.go") || (!options.create && !options.show) {
		return nil
	}
	var actions []goAction
	for _, decl := range analysis.active.ast.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range group.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok || typeSpec.Assign.IsValid() || typeSpec.TypeParams != nil || typeSpec.Name.Name == "_" {
				continue
			}
			if _, ok := typeSpec.Type.(*ast.InterfaceType); !ok {
				continue
			}
			obj := analysis.info.Defs[typeSpec.Name]
			if obj == nil {
				continue
			}
			iface, ok := obj.Type().Underlying().(*types.Interface)
			if !ok || !iface.IsMethodSet() || iface.NumMethods() == 0 {
				continue
			}
			if action, ok := fakeAction(analysis, typeSpec, iface, path, documents, options); ok {
				actions = append(actions, action)
			}
		}
	}
	return actions
}

func fakeAction(analysis *goAnalysis, spec *ast.TypeSpec, iface *types.Interface, source string, docs map[string]lspDocument, options clientOptions) (goAction, bool) {
	label := spec.Name.Name
	name := "fake" + exportedName(label)
	if analysis.pkg.Scope().Lookup(name) != nil {
		return goAction{}, false
	}
	action := goAction{commandID: fakeCommand, span: analysis.active.span(analysis.files, spec.Name)}
	stem := strings.TrimSuffix(filepath.Base(source), ".go")
	path := filepath.Join(filepath.Dir(source), "fake_"+label+"_"+stem+"_test.go")
	if _, err := os.Lstat(path); !os.IsNotExist(err) || docs[path].URI != "" {
		if options.show {
			if target, err := goFileBuffer(analysis.files, path, docs); err == nil && target.ast.Name.Name == analysis.pkg.Name() {
				for _, decl := range target.ast.Decls {
					if group, ok := decl.(*ast.GenDecl); ok {
						for _, spec := range group.Specs {
							if spec, ok := spec.(*ast.TypeSpec); ok && spec.Name.Name == name {
								action.title = "Open fake " + name
								action.open = &goLocation{target.doc.URI, target.position(analysis.files, spec.Name.Pos())}
								return action, true
							}
						}
					}
				}
			}
		}
		return goAction{}, false
	}
	if !options.edit || !options.create || testPackageDeclares(analysis, docs, name) {
		return goAction{}, false
	}
	code, position, ok := fakeCode(analysis, iface, label, name)
	if !ok {
		return goAction{}, false
	}
	action.title = "Generate fake for " + label
	action.detail = "Create " + name + " with configurable responses and recorded calls."
	action.uri = fileURI(path)
	action.create = true
	action.edits = []goTextEdit{insertText(lspPosition{}, code)}
	if options.show {
		action.open = &goLocation{action.uri, position}
	}
	return action, true
}

func testPackageDeclares(analysis *goAnalysis, docs map[string]lspDocument, name string) bool {
	dir := filepath.Dir(fileURIPath(analysis.active.doc.URI))
	for _, path := range siblingGoFiles(dir) {
		if strings.HasSuffix(path, "_test.go") {
			buffer, err := goFileBuffer(analysis.files, path, docs)
			if err == nil && declaresName([]goBuffer{buffer}, analysis.pkg.Name(), name) {
				return true
			}
		}
	}
	return false
}

func fakeCode(analysis *goAnalysis, iface *types.Interface, label, name string) (string, lspPosition, bool) {
	imports := newMethodImports(analysis, goBuffer{})
	for _, builtin := range []string{"append", "panic", "nil"} {
		if analysis.pkg.Scope().Lookup(builtin) != nil {
			return "", lspPosition{}, false
		}
	}
	used := make(map[string]bool)
	for i := 0; i < iface.NumMethods(); i++ {
		used[iface.Method(i).Name()] = true
	}
	syncName := imports.qualify(types.NewPackage("sync", "sync"))
	mutex := fakeMember("mu", used)
	var fields, methods strings.Builder
	fmt.Fprintf(&fields, "\t%s %s.Mutex\n", mutex, syncName)
	for i := 0; i < iface.NumMethods(); i++ {
		method := iface.Method(i)
		signature := method.Type().(*types.Signature)
		if !accessibleObject(method, analysis.pkg) || !signatureAccessible(signature, analysis.pkg) {
			return "", lspPosition{}, false
		}
		writeFakeMethod(&fields, &methods, name, mutex, method.Name(), signature, imports, used)
	}

	var code strings.Builder
	fmt.Fprintf(&code, "%spackage %s\n\n", buildConstraints(analysis.active.ast), analysis.pkg.Name())
	sort.Strings(imports.declarations)
	for _, declaration := range imports.declarations {
		fmt.Fprintln(&code, declaration)
	}
	fmt.Fprintf(&code, "\ntype %s struct {\n%s}\n\nvar _ %s = (*%s)(nil)\n\n%s", name, fields.String(), label, name, methods.String())
	formatted, err := format.Source([]byte(code.String()))
	if err != nil {
		return "", lspPosition{}, false
	}
	text := string(formatted)
	return text, positionAt(text, strings.Index(text, "\ntype "+name)+len("\ntype ")), true
}

func writeFakeMethod(fields, methods *strings.Builder, fake, mutex, name string, signature *types.Signature, imports *methodImports, used map[string]bool) {
	callback := fakeMember(name+"Func", used)
	calls := fakeMember(name+"Calls", used)
	params := make([]*types.Var, signature.Params().Len())
	results := make([]*types.Var, signature.Results().Len())
	args := make([]string, len(params))
	record := make([]string, len(params))
	var recordType strings.Builder
	recordType.WriteString("struct {")
	for i := range params {
		t := signature.Params().At(i).Type()
		arg := "arg" + strconv.Itoa(i+1)
		params[i] = types.NewParam(0, nil, arg, t)
		args[i], record[i] = arg, arg
		typeText := types.TypeString(t, imports.qualify)
		fmt.Fprintf(&recordType, " Arg%d %s;", i+1, typeText)
		if signature.Variadic() && i == len(params)-1 {
			args[i] += "..."
			record[i] = fmt.Sprintf("append(%s(nil), %s...)", typeText, arg)
		}
	}
	recordType.WriteString(" }")
	for i := range results {
		results[i] = types.NewParam(0, nil, "", signature.Results().At(i).Type())
	}
	sig := strings.TrimPrefix(types.TypeString(types.NewSignatureType(nil, nil, nil, types.NewTuple(params...), types.NewTuple(results...), signature.Variadic()), imports.qualify), "func")
	fmt.Fprintf(fields, "\t%s func%s\n\t%s []%s\n", callback, sig, calls, recordType.String())
	fmt.Fprintf(methods, "func (f *%s) %s%s {\n\tf.%s.Lock()\n", fake, name, sig, mutex)
	fmt.Fprintf(methods, "\tf.%s = append(f.%s, %s{%s})\n\tf.%s.Unlock()\n", calls, calls, recordType.String(), strings.Join(record, ", "), mutex)
	fmt.Fprintf(methods, "\tif f.%s == nil {\n\t\tpanic(%s)\n\t}\n\t", callback, strconv.Quote(fake+"."+name+": set "+callback))
	if len(results) != 0 {
		methods.WriteString("return ")
	}
	fmt.Fprintf(methods, "f.%s(%s)\n}\n\n", callback, strings.Join(args, ", "))
}

func fakeMember(name string, used map[string]bool) string {
	candidate := name
	for i := 2; used[candidate]; i++ {
		candidate = name + strconv.Itoa(i)
	}
	used[candidate] = true
	return candidate
}
