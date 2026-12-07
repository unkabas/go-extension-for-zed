package main

import (
	"context"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type goBuffer struct {
	doc lspDocument
	ast *ast.File
}

func (buffer goBuffer) span(files *token.FileSet, node ast.Node) lspRange {
	return lspRange{buffer.position(files, node.Pos()), buffer.position(files, node.End())}
}

func (buffer goBuffer) position(files *token.FileSet, pos token.Pos) lspPosition {
	return positionAt(buffer.doc.Text, files.PositionFor(pos, false).Offset)
}

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

func fileURIPath(uri string) string {
	target, err := url.Parse(uri)
	if err != nil || target.Scheme != "file" || (target.Host != "" && target.Host != "localhost") {
		return ""
	}
	path := filepath.FromSlash(target.Path)
	if !filepath.IsAbs(path) {
		return ""
	}
	return filepath.Clean(path)
}

func positionAt(text string, offset int) lspPosition {
	before := text[:offset]
	position := lspPosition{Line: strings.Count(before, "\n")}
	for _, r := range before[strings.LastIndexByte(before, '\n')+1:] {
		position.Character++
		if r > 0xffff {
			position.Character++
		}
	}
	return position
}

func beforePosition(a, b lspPosition) bool {
	return a.Line < b.Line || a.Line == b.Line && a.Character < b.Character
}

func parseBuffer(files *token.FileSet, path string, doc lspDocument) (goBuffer, error) {
	file, err := parser.ParseFile(files, path, doc.Text, parser.ParseComments|parser.SkipObjectResolution)
	return goBuffer{doc, file}, err
}

func siblingGoFiles(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type().IsRegular() && strings.HasSuffix(name, ".go") && name[0] != '.' && name[0] != '_' {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	return paths
}

func goFileBuffer(files *token.FileSet, path string, docs map[string]lspDocument) (goBuffer, error) {
	doc, open := docs[path]
	if !open {
		content, err := os.ReadFile(path)
		if err != nil {
			return goBuffer{}, err
		}
		doc = lspDocument{URI: fileURI(path), Text: string(content)}
	}
	return parseBuffer(files, path, doc)
}

type goAnalysis struct {
	files   *token.FileSet
	active  goBuffer
	buffers map[string]goBuffer
	info    *types.Info
	pkg     *types.Package
}

// A server built with -trimpath may have no default GOROOT.
func configureGoImporter() {
	if build.Default.GOROOT != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT")
	cmd.Env = append(cmd.Environ(), "GOTOOLCHAIN=local")
	if out, err := cmd.Output(); err == nil {
		build.Default.GOROOT = strings.TrimSpace(string(out))
	}
}

type workspaceImports map[string]types.Importer

func (workspaces workspaceImports) forDir(dir string) types.Importer {
	key := dir
	for parent := dir; ; parent = filepath.Dir(parent) {
		if _, err := os.Stat(filepath.Join(parent, "go.mod")); err == nil {
			key = parent
			break
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	if workspaces[key] == nil {
		workspaces[key] = importer.ForCompiler(token.NewFileSet(), "source", nil)
	}
	return workspaces[key]
}

func checkGoPackage(files *token.FileSet, path string, active goBuffer, docs map[string]lspDocument, imports workspaceImports) *goAnalysis {
	analysis := &goAnalysis{files: files, active: active, buffers: map[string]goBuffer{path: active}}
	dir := filepath.Dir(path)
	asts := []*ast.File{active.ast}
	for _, other := range siblingGoFiles(dir) {
		if other == path || (strings.HasSuffix(other, "_test.go") && !strings.HasSuffix(path, "_test.go")) {
			continue
		}
		if match, err := build.Default.MatchFile(dir, filepath.Base(other)); err != nil || !match {
			continue
		}
		buffer, err := goFileBuffer(files, other, docs)
		if err == nil && buffer.ast.Name.Name == active.ast.Name.Name {
			analysis.buffers[other] = buffer
			asts = append(asts, buffer.ast)
		}
	}
	analysis.info = &types.Info{
		Types:     make(map[ast.Expr]types.TypeAndValue),
		Defs:      make(map[*ast.Ident]types.Object),
		Uses:      make(map[*ast.Ident]types.Object),
		Implicits: make(map[ast.Node]types.Object),
	}
	// The source importer uses this directory to resolve module dependencies.
	// Requests are handled sequentially and the context is restored after checking.
	previousDir := build.Default.Dir
	build.Default.Dir = dir
	defer func() { build.Default.Dir = previousDir }()
	checker := types.Config{Importer: imports.forDir(dir), Error: func(error) {}}
	analysis.pkg, _ = checker.Check(active.ast.Name.Name, files, asts, analysis.info)
	return analysis
}

// appendCode preserves the file and adds a declaration after its final line.
func appendCode(buffer goBuffer, code string) (goTextEdit, lspPosition) {
	text := buffer.doc.Text
	offset := len(text)
	prefix := "\n\n"
	if strings.HasSuffix(text, "\n\n") {
		prefix = ""
	} else if strings.HasSuffix(text, "\n") {
		prefix = "\n"
	}
	return insertText(positionAt(text, offset), prefix+code), positionAt(text+prefix, offset+len(prefix))
}

// Add separate import declarations before the first declaration and its doc comment.
func insertImports(files *token.FileSet, buffer goBuffer, declarations []string) goTextEdit {
	sort.Strings(declarations)
	if len(buffer.ast.Decls) > 0 {
		decl := buffer.ast.Decls[0]
		pos := decl.Pos()
		switch decl := decl.(type) {
		case *ast.GenDecl:
			if decl.Doc != nil {
				pos = decl.Doc.Pos()
			}
		case *ast.FuncDecl:
			if decl.Doc != nil {
				pos = decl.Doc.Pos()
			}
		}
		offset := files.PositionFor(pos, false).Offset
		if line := strings.LastIndexByte(buffer.doc.Text[:offset], '\n') + 1; strings.TrimSpace(buffer.doc.Text[line:offset]) == "" && line > 0 {
			return insertText(positionAt(buffer.doc.Text, line), strings.Join(declarations, "\n")+"\n\n")
		}
		return insertText(buffer.position(files, pos), "\n\n"+strings.Join(declarations, "\n")+"\n\n")
	}
	edit, _ := appendCode(buffer, strings.Join(declarations, "\n")+"\n")
	return edit
}

// appendDeclaration adds a declaration and any imports, returning its new position.
func appendDeclaration(files *token.FileSet, target goBuffer, imports []string, code string) ([]goTextEdit, lspPosition) {
	if len(imports) > 0 && len(target.ast.Decls) == 0 {
		sort.Strings(imports)
		prefix := strings.Join(imports, "\n") + "\n\n"
		edit, position := appendCode(target, prefix+code)
		position.Line += strings.Count(prefix, "\n")
		return []goTextEdit{edit}, position
	}
	edit, position := appendCode(target, code)
	edits := []goTextEdit{edit}
	if len(imports) > 0 {
		importEdit := insertImports(files, target, imports)
		edits = append(edits, importEdit)
		position.Line += strings.Count(importEdit.text, "\n")
	}
	return edits, position
}

func offsetAt(text string, position lspPosition) (int, bool) {
	if position.Line < 0 || position.Character < 0 {
		return 0, false
	}
	start := 0
	for i := 0; i < position.Line; i++ {
		line := strings.IndexByte(text[start:], '\n')
		if line < 0 {
			return 0, false
		}
		start += line + 1
	}
	units := 0
	for offset, r := range text[start:] {
		if units == position.Character {
			return start + offset, true
		}
		if r == '\n' || units > position.Character {
			return 0, false
		}
		units++
		if r > 0xffff {
			units++
		}
	}
	return len(text), units == position.Character
}
