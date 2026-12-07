package main

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

func testActions(files *token.FileSet, path string, active goBuffer, docs map[string]lspDocument, options clientOptions) []goAction {
	dir := filepath.Dir(path)
	activeIsTest := strings.HasSuffix(path, "_test.go")
	pkg := active.ast.Name.Name
	preferred := strings.TrimSuffix(path, ".go") + "_test.go"
	if activeIsTest {
		pkg = strings.TrimSuffix(pkg, "_test")
		preferred = strings.TrimSuffix(path, "_test.go") + ".go"
	}
	paths := siblingGoFiles(dir)
	buffers := make([]goBuffer, 0)
	for _, other := range paths {
		if strings.HasSuffix(other, "_test.go") == activeIsTest {
			continue
		}
		if match, err := build.Default.MatchFile(dir, filepath.Base(other)); err != nil || !match {
			continue
		}
		buffer, err := goFileBuffer(files, other, docs)
		if err != nil {
			continue
		}
		name := buffer.ast.Name.Name
		if name == pkg || (!activeIsTest && name == pkg+"_test") {
			buffers = append(buffers, buffer)
		}
	}
	var destination *testDestination
	if !activeIsTest && options.edit {
		destination = prepareTestDestination(files, active, preferred, docs, buffers, options.create)
	}
	var actions []goAction
	for _, decl := range active.ast.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if activeIsTest {
			if !isTestFunction(active.ast, fn) {
				continue
			}
			target, source := findFunction(buffers, preferred, func(file *ast.File, source *ast.FuncDecl) bool {
				expected := testName(source)
				return expected != "" && (expected == fn.Name.Name || combinedTestName(source, expected) == fn.Name.Name)
			})
			if source != nil {
				actions = append(actions, goAction{
					commandID: testCommand, title: "Open source for " + fn.Name.Name,
					span: active.span(files, fn.Name),
					open: &goLocation{target.doc.URI, target.position(files, source.Name.Pos())},
				})
			}
			continue
		}
		name := testName(fn)
		if name == "" {
			continue
		}
		benchmarkName := "Benchmark" + strings.TrimPrefix(name, "Test")
		benchTarget, benchmark := findFunction(buffers, preferred, func(file *ast.File, candidate *ast.FuncDecl) bool {
			return candidate.Name.Name == benchmarkName && isTestingFunction(file, candidate, "B")
		})
		if benchmark != nil {
			actions = append(actions, goAction{
				commandID: testCommand, title: "Open benchmark " + benchmarkName,
				span: active.span(files, fn.Name), quickFix: true, menuOnly: true,
				open: &goLocation{benchTarget.doc.URI, benchTarget.position(files, benchmark.Name.Pos())},
			})
		} else if destination != nil {
			if action, ok := destination.createAction(files, active, fn, benchmarkName, buffers, benchmarkStyle); ok {
				actions = append(actions, action)
			}
		}

		target, test := findFunction(buffers, preferred, func(file *ast.File, test *ast.FuncDecl) bool {
			return (test.Name.Name == name || test.Name.Name == combinedTestName(fn, name)) && isTestFunction(file, test)
		})
		if test != nil {
			actions = append(actions, goAction{
				commandID: testCommand, title: "Open test " + test.Name.Name,
				span: active.span(files, fn.Name),
				open: &goLocation{target.doc.URI, target.position(files, test.Name.Pos())},
			})
			actions = append(actions, goAction{
				commandID: testCommand, title: "Open " + test.Name.Name + " for debugging",
				span: active.span(files, fn.Name), quickFix: true, menuOnly: true,
				open: &goLocation{target.doc.URI, target.position(files, test.Name.Pos())},
			})
			if uniqueRunnableTest(buffers, test) {
				job := testRun{target.doc.URI, test.Name.Name}
				title := "Run test "
				if options.runner != nil && options.runner.failedTest(job) {
					title = "Rerun failed "
				}
				actions = append(actions, goAction{
					commandID: testCommand, title: title + test.Name.Name,
					span: active.span(files, fn.Name), quickFix: true,
					run: &job,
				})
			}
			continue
		}
		if destination != nil {
			for _, style := range []testStyle{simpleStyle, tableStyle} {
				if action, ok := destination.createAction(files, active, fn, name, buffers, style); ok {
					actions = append(actions, action)
				}
			}
		}
	}
	return actions
}

func uniqueRunnableTest(buffers []goBuffer, selected *ast.FuncDecl) bool {
	for _, buffer := range buffers {
		for _, decl := range buffer.ast.Decls {
			if test, ok := decl.(*ast.FuncDecl); ok && test != selected && test.Name.Name == selected.Name.Name && isTestFunction(buffer.ast, test) {
				// go test -run matches the name in both the package and its external tests.
				return false
			}
		}
	}
	return true
}

func findFunction(buffers []goBuffer, preferred string, match func(*ast.File, *ast.FuncDecl) bool) (goBuffer, *ast.FuncDecl) {
	var target goBuffer
	var found *ast.FuncDecl
	ambiguous := false
	for _, buffer := range buffers {
		for _, decl := range buffer.ast.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && match(buffer.ast, fn) {
				if fileURIPath(buffer.doc.URI) == preferred {
					return buffer, fn
				}
				if found == nil {
					target, found = buffer, fn
				} else {
					ambiguous = true
				}
			}
		}
	}
	if ambiguous {
		return goBuffer{}, nil
	}
	return target, found
}

func testName(fn *ast.FuncDecl) string {
	name := fn.Name.Name
	if name == "_" || (name == "init" && fn.Recv == nil) {
		return ""
	}
	if fn.Recv == nil {
		if name == "main" || name == "Main" {
			return "TestMainFunction"
		}
		return "Test" + exportedName(name)
	}
	receiver := receiverName(fn)
	if receiver == nil {
		return ""
	}
	return "Test" + exportedName(receiver.Name) + "_" + exportedName(name)
}

func testSubjectExported(fn *ast.FuncDecl) bool {
	receiver := receiverName(fn)
	return fn.Name.IsExported() && (fn.Recv == nil || receiver != nil && receiver.IsExported())
}

func receiverName(fn *ast.FuncDecl) *ast.Ident {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return nil
	}
	receiver := fn.Recv.List[0].Type
	for {
		switch expr := receiver.(type) {
		case *ast.StarExpr:
			receiver = expr.X
		case *ast.ParenExpr:
			receiver = expr.X
		case *ast.IndexExpr:
			receiver = expr.X
		case *ast.IndexListExpr:
			receiver = expr.X
		case *ast.Ident:
			return expr
		default:
			return nil
		}
	}
}

func exportedName(name string) string {
	for _, r := range name {
		return string(unicode.ToUpper(r)) + name[len(string(r)):]
	}
	return name
}

func combinedTestName(fn *ast.FuncDecl, name string) string {
	if fn.Recv == nil {
		return name
	}
	prefix := strings.TrimSuffix(name, "_"+exportedName(fn.Name.Name))
	return prefix + exportedName(fn.Name.Name)
}

func testingImport(file *ast.File) (string, bool) {
	if file == nil {
		return "", false
	}
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err == nil && path == "testing" {
			if spec.Name != nil {
				return spec.Name.Name, true
			}
			return "testing", true
		}
	}
	return "", false
}

func isTestFunction(file *ast.File, fn *ast.FuncDecl) bool {
	return fn.Name.Name != "TestMain" && strings.HasPrefix(fn.Name.Name, "Test") && isTestingFunction(file, fn, "T")
}

func isTestingFunction(file *ast.File, fn *ast.FuncDecl, typ string) bool {
	if fn.Recv != nil || fn.Type.TypeParams != nil || fn.Type.Results != nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	param := fn.Type.Params.List[0]
	pointer, ok := param.Type.(*ast.StarExpr)
	if !ok || len(param.Names) > 1 {
		return false
	}
	name, imported := testingImport(file)
	if name == "." {
		ident, ok := pointer.X.(*ast.Ident)
		return ok && ident.Name == typ
	}
	sel, ok := pointer.X.(*ast.SelectorExpr)
	if ok {
		ident, ok := sel.X.(*ast.Ident)
		return imported && ok && ident.Name == name && sel.Sel.Name == typ
	}
	return false
}

type testDestination struct {
	target         goBuffer
	path           string
	internalImport string
	externalImport string
	create         bool
	needsHeader    bool
	external       bool
}

func prepareTestDestination(files *token.FileSet, active goBuffer, path string, docs map[string]lspDocument, tests []goBuffer, canCreate bool) *testDestination {
	target, err := goFileBuffer(files, path, docs)
	create := os.IsNotExist(err)
	empty := target.doc.URI != "" && target.doc.Text == ""
	if err != nil && !create && !empty || create && !canCreate {
		return nil
	}
	pkg := active.ast.Name.Name
	destination := &testDestination{target: target, path: path, create: create, needsHeader: create || empty}
	if destination.needsHeader {
		inferred, _, err := packageFor(path, "")
		destination.external = err == nil && inferred == pkg+"_test" && pkg != "main"
	} else {
		targetPackage := target.ast.Name.Name
		if targetPackage != pkg && targetPackage != pkg+"_test" {
			return nil
		}
		destination.external = targetPackage == pkg+"_test"
		if qualifier, imported := testingImport(target.ast); imported {
			if qualifier == "_" {
				return nil
			}
			destination.internalImport = qualifier
			destination.externalImport = qualifier
			return destination
		}
	}

	packageBuffers := append(append([]goBuffer(nil), tests...), active)
	dir := filepath.Dir(fileURIPath(active.doc.URI))
	for _, other := range siblingGoFiles(dir) {
		if other != fileURIPath(active.doc.URI) && !strings.HasSuffix(other, "_test.go") {
			buffer, err := goFileBuffer(files, other, docs)
			if err == nil {
				packageBuffers = append(packageBuffers, buffer)
			}
		}
	}
	destination.internalImport = availableTestingName(packageBuffers, pkg)
	destination.externalImport = availableTestingName(tests, pkg+"_test")
	return destination
}

func availableTestingName(buffers []goBuffer, pkg string) string {
	name := "testing"
	for i := 2; declaresName(buffers, pkg, name); i++ {
		name = "testing" + strconv.Itoa(i)
	}
	return name
}

type testStyle int

const (
	simpleStyle testStyle = iota
	tableStyle
	benchmarkStyle
)

func (destination *testDestination) createAction(files *token.FileSet, active goBuffer, fn *ast.FuncDecl, name string, buffers []goBuffer, style testStyle) (goAction, bool) {
	var action goAction
	pkg := active.ast.Name.Name
	qualifier := destination.internalImport
	if destination.external && (!destination.needsHeader || testSubjectExported(fn)) {
		pkg += "_test"
		qualifier = destination.externalImport
	}
	for _, buffer := range buffers {
		if buffer.ast.Name.Name != pkg {
			continue
		}
		for _, decl := range buffer.ast.Decls {
			if existing, ok := decl.(*ast.FuncDecl); ok && existing.Recv == nil && existing.Name.Name == name {
				return action, false
			}
		}
	}
	target, path, create := destination.target, destination.path, destination.create
	_, imported := testingImport(target.ast)

	if qualifier == "." {
		qualifier = ""
	} else {
		qualifier += "."
	}
	stub, title := testStub(fn.Name.Name, name, qualifier, style)
	if qualifier == "" {
		qualifier = "."
	} else {
		qualifier = strings.TrimSuffix(qualifier, ".")
	}
	action = goAction{commandID: testCommand, title: title,
		span: active.span(files, fn.Name), uri: fileURI(path), create: create, quickFix: true}
	var position lspPosition
	if destination.needsHeader {
		prefix := buildConstraints(active.ast) + "package " + pkg + "\n\n" + testingDeclaration(qualifier) + "\n\n"
		action.edits = []goTextEdit{insertText(lspPosition{}, prefix+stub)}
		position = positionAt(prefix, len(prefix))
	} else {
		if !imported && len(target.ast.Decls) == 0 {
			stub = testingDeclaration(qualifier) + "\n\n" + stub
		}
		insert, start := appendCode(target, stub)
		position = start
		action.edits = []goTextEdit{insert}
		if !imported && len(target.ast.Decls) != 0 {
			edit := insertImports(files, target, []string{testingDeclaration(qualifier)})
			action.edits = append(action.edits, edit)
			position.Line += strings.Count(edit.text, "\n")
		} else if !imported {
			position.Line += 2
		}
	}
	position.Line++ // Jump into the test body.
	position.Character = 1
	action.open = &goLocation{action.uri, position}
	return action, true
}

func testStub(subject, name, prefix string, style testStyle) (string, string) {
	switch style {
	case tableStyle:
		return fmt.Sprintf(`func %s(t *%sT) {
	t.Skip(%s)
	tests := []struct {
		name string
	}{
		{name: "first case"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *%sT) {
			// TODO: exercise the case and check the result.
		})
	}
}
`, name, prefix, strconv.Quote("TODO: add test cases for "+subject), prefix), "Create table test " + name
	case benchmarkStyle:
		return fmt.Sprintf(`func %s(b *%sB) {
	b.Skip(%s)
	for i := 0; i < b.N; i++ {
		// TODO: call the code being measured.
	}
}
`, name, prefix, strconv.Quote("TODO: benchmark "+subject)), "Create benchmark " + name
	default:
		return fmt.Sprintf("func %s(t *%sT) {\n\tt.Skip(%s)\n}\n", name, prefix, strconv.Quote("TODO: add test cases for "+subject)), "Create test " + name
	}
}

func declaresName(buffers []goBuffer, pkg, name string) bool {
	for _, buffer := range buffers {
		if buffer.ast.Name.Name != pkg {
			continue
		}
		for _, spec := range buffer.ast.Imports {
			if spec.Name != nil && spec.Name.Name == name {
				return true
			}
			if path, err := strconv.Unquote(spec.Path.Value); spec.Name == nil && err == nil && filepath.Base(path) == name {
				return true
			}
		}
		// SkipObjectResolution is used for parsing. Inspect top-level declarations.
		for _, decl := range buffer.ast.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil && decl.Name.Name == name {
					return true
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						if spec.Name.Name == name {
							return true
						}
					case *ast.ValueSpec:
						for _, ident := range spec.Names {
							if ident.Name == name {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}

func testingDeclaration(name string) string {
	if name == "testing" {
		return "import \"testing\""
	}
	return "import " + name + " \"testing\""
}

func buildConstraints(file *ast.File) string {
	var lines []string
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//go:build ") || strings.HasPrefix(comment.Text, "// +build ") {
				lines = append(lines, comment.Text)
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n\n"
}
