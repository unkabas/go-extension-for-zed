package main

import (
	"bufio"
	"context"
	"encoding/json"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type navigationQuery struct {
	method   string
	name     string
	source   goLocation
	fallback []namedLocation
}

type namedLocation struct {
	label string
	goLocation
}

func navigationActions(analysis *goAnalysis, hasGopls bool, position *lspPosition) []goAction {
	var actions []goAction
	namedTypes := packageNamedTypes(analysis.pkg)
	for _, decl := range analysis.active.ast.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			actions = append(actions, symbolNavigation(analysis, decl.Name, hasGopls, position, namedTypes)...)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				if spec, ok := spec.(*ast.TypeSpec); ok {
					actions = append(actions, symbolNavigation(analysis, spec.Name, hasGopls, position, namedTypes)...)
					if iface, ok := spec.Type.(*ast.InterfaceType); ok {
						for _, method := range iface.Methods.List {
							for _, name := range method.Names {
								actions = append(actions, symbolNavigation(analysis, name, hasGopls, position, namedTypes)...)
							}
						}
					}
				}
			}
		}
	}
	return actions
}

func symbolNavigation(analysis *goAnalysis, name *ast.Ident, hasGopls bool, position *lspPosition, namedTypes []*types.Named) []goAction {
	obj := analysis.info.Defs[name]
	if obj == nil || name.Name == "init" || name.Name == "_" {
		return nil
	}
	span := analysis.active.span(analysis.files, name)
	if position != nil && *position != span.Start {
		return nil
	}
	source := goLocation{analysis.active.doc.URI, span.Start}
	var actions []goAction
	var uses []namedLocation
	if position != nil || !hasGopls {
		uses = localUses(analysis, obj)
	}
	if hasGopls || len(uses) != 0 {
		actions = append(actions, goAction{
			commandID: navigationCommand, title: "Usages of " + name.Name, span: span, quickFix: true, menuOnly: true,
			navigation: &navigationQuery{"textDocument/references", name.Name, source, uses},
		})
	}
	relations, title := localImplementations(analysis, obj, namedTypes)
	if title != "" && (hasGopls || len(relations) != 0) {
		var labels []string
		for _, relation := range relations[:min(len(relations), 5)] {
			labels = append(labels, relation.label)
		}
		detail := ""
		if len(labels) != 0 {
			detail = "In this package: " + strings.Join(labels, ", ")
		}
		actions = append(actions, goAction{
			commandID: navigationCommand, title: title, detail: detail, span: span, quickFix: true,
			menuOnly:   len(relations) == 0 && title == "Implements",
			navigation: &navigationQuery{"textDocument/implementation", name.Name, source, relations},
		})
	}
	return actions
}

func localUses(analysis *goAnalysis, target types.Object) []namedLocation {
	var results []namedLocation
	for ident, obj := range analysis.info.Uses {
		if obj == target {
			if location, ok := localLocation(analysis, ident.Pos(), ident.Name); ok {
				results = append(results, location)
			}
		}
	}
	return orderedLocations(results)
}

func localImplementations(analysis *goAnalysis, symbol types.Object, namedTypes []*types.Named) ([]namedLocation, string) {
	var subject *types.Named
	var method *types.Func
	switch symbol := symbol.(type) {
	case *types.TypeName:
		subject, _ = types.Unalias(symbol.Type()).(*types.Named)
	case *types.Func:
		sig := symbol.Signature()
		if sig.Recv() != nil {
			t := types.Unalias(sig.Recv().Type())
			if pointer, ok := t.(*types.Pointer); ok {
				t = types.Unalias(pointer.Elem())
			}
			subject, _ = t.(*types.Named)
			method = symbol
		} else {
			// Interface methods can have no receiver in the type checker.
			for _, other := range namedTypes {
				if iface, ok := other.Underlying().(*types.Interface); ok {
					for i := 0; i < iface.NumExplicitMethods(); i++ {
						if iface.ExplicitMethod(i) == symbol {
							subject, method = other, symbol
						}
					}
				}
			}
		}
	}
	if subject == nil || subject.TypeParams().Len() != 0 {
		return nil, ""
	}
	subjectIface, isInterface := subject.Underlying().(*types.Interface)
	title := "Implements"
	if isInterface {
		if !subjectIface.IsMethodSet() || subjectIface.NumMethods() == 0 {
			return nil, ""
		}
		title = "Implementations"
	}
	var targets []namedLocation
	for _, other := range namedTypes {
		if other == subject || other.TypeParams().Len() != 0 {
			continue
		}
		otherIface, otherIsInterface := other.Underlying().(*types.Interface)
		if otherIsInterface == isInterface {
			continue
		}
		var concrete types.Type = other
		iface := subjectIface
		if !isInterface {
			concrete, iface = subject, otherIface
		}
		if !iface.IsMethodSet() || iface.NumMethods() == 0 {
			continue
		}
		if !types.Implements(concrete, iface) {
			concrete = types.NewPointer(concrete)
			if !types.Implements(concrete, iface) {
				continue
			}
		}
		pos, label := other.Obj().Pos(), other.Obj().Name()
		if method != nil {
			var set *types.MethodSet
			if isInterface {
				set = types.NewMethodSet(concrete)
			} else {
				set = types.NewMethodSet(other)
			}
			selected := set.Lookup(method.Pkg(), method.Name())
			if selected == nil {
				continue
			}
			pos, label = selected.Obj().Pos(), label+"."+method.Name()
		}
		if location, ok := localLocation(analysis, pos, label); ok {
			targets = append(targets, location)
		}
	}
	return orderedLocations(targets), title
}

func packageNamedTypes(pkg *types.Package) []*types.Named {
	var named []*types.Named
	for _, name := range pkg.Scope().Names() {
		if t, ok := pkg.Scope().Lookup(name).(*types.TypeName); ok && !t.IsAlias() {
			if n, ok := t.Type().(*types.Named); ok {
				named = append(named, n)
			}
		}
	}
	return named
}

func localLocation(analysis *goAnalysis, pos token.Pos, label string) (namedLocation, bool) {
	path := analysis.files.PositionFor(pos, false).Filename
	if buffer, ok := analysis.buffers[path]; ok {
		return namedLocation{label, goLocation{buffer.doc.URI, buffer.position(analysis.files, pos)}}, true
	}
	return namedLocation{}, false
}

func orderedLocations(results []namedLocation) []namedLocation {
	slices.SortFunc(results, func(a, b namedLocation) int {
		if a.uri != b.uri {
			return strings.Compare(a.uri, b.uri)
		}
		if a.position.Line != b.position.Line {
			return a.position.Line - b.position.Line
		}
		return a.position.Character - b.position.Character
	})
	return slices.CompactFunc(results, func(a, b namedLocation) bool { return a.goLocation == b.goLocation })
}

func findGopls() string {
	if configured := os.Getenv("ZED_GO_GOPLS"); configured != "" {
		if configured == "off" {
			return ""
		}
		return configured
	}
	if path, err := exec.LookPath("gopls"); err == nil {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	data := filepath.Join(home, ".local", "share", "zed")
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		data = filepath.Join(xdg, "zed")
	}
	if runtime.GOOS == "darwin" {
		data = filepath.Join(home, "Library", "Application Support", "Zed")
	}
	cached, _ := filepath.Glob(filepath.Join(data, "languages", "gopls", "gopls_*"))
	var newest time.Time
	var executable string
	for _, file := range cached {
		if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 && info.ModTime().After(newest) {
			newest, executable = info.ModTime(), file
		}
	}
	return executable
}

func navigationRoot(path string) string {
	dir := filepath.Dir(path)
	if work := os.Getenv("GOWORK"); work != "" && work != "off" && filepath.IsAbs(work) {
		return filepath.Dir(work)
	}
	var module string
	for parent := dir; ; parent = filepath.Dir(parent) {
		if os.Getenv("GOWORK") != "off" {
			if _, err := os.Stat(filepath.Join(parent, "go.work")); err == nil {
				return parent
			}
		}
		if module == "" {
			if _, err := os.Stat(filepath.Join(parent, "go.mod")); err == nil {
				module = parent
			}
		}
		if filepath.Dir(parent) == parent {
			break
		}
	}
	if module != "" {
		return module
	}
	return dir
}

func queryNavigation(parent context.Context, gopls string, query navigationQuery, docs map[string]lspDocument) ([]namedLocation, bool) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	root := navigationRoot(fileURIPath(query.source.uri))
	cmd := exec.CommandContext(ctx, gopls, "serve")
	cmd.Dir = root
	cmd.Env = append(cmd.Environ(), "GOTELEMETRY=off")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, false
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, false
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	reader := bufio.NewReader(stdout)
	send := func(method string, id string, params any) error {
		msg := map[string]any{"method": method, "params": params}
		if id != "" {
			msg["id"] = id
		}
		return writeLSPMessage(stdin, msg)
	}
	wait := func(id string) (json.RawMessage, bool) {
		for {
			msg, err := readLSPMessage(reader)
			if err != nil {
				return nil, false
			}
			if msg.Method == "" {
				var replyID string
				if json.Unmarshal(msg.ID, &replyID) == nil && replyID == id {
					return msg.Result, len(msg.Result) > 0
				}
			} else if len(msg.ID) > 0 {
				if writeLSPMessage(stdin, map[string]any{"id": msg.ID, "result": nil}) != nil {
					return nil, false
				}
			}
		}
	}
	folders := []map[string]string{{"uri": fileURI(root), "name": filepath.Base(root)}}
	if send("initialize", "init", map[string]any{
		"rootUri": fileURI(root), "workspaceFolders": folders,
		"capabilities": map[string]any{"general": map[string]any{"positionEncodings": []string{"utf-16"}}},
	}) != nil {
		return nil, false
	}
	if _, ok := wait("init"); !ok || send("initialized", "", map[string]any{}) != nil {
		return nil, false
	}
	for path, doc := range docs {
		rel, err := filepath.Rel(root, path)
		if doc.URI != query.source.uri && (err != nil || !filepath.IsLocal(rel) || !strings.HasSuffix(path, ".go")) {
			continue
		}
		if send("textDocument/didOpen", "", map[string]any{"textDocument": map[string]any{
			"uri": doc.URI, "version": doc.Version, "text": doc.Text, "languageId": "go",
		}}) != nil {
			return nil, false
		}
	}
	if send(query.method, "lookup", map[string]any{
		"textDocument": map[string]any{"uri": query.source.uri}, "position": query.source.position,
		"context": map[string]any{"includeDeclaration": false},
	}) != nil {
		return nil, false
	}
	raw, ok := wait("lookup")
	if !ok {
		return nil, false
	}
	var locations []struct {
		URI       string   `json:"uri"`
		Range     lspRange `json:"range"`
		TargetURI string   `json:"targetUri"`
		Selection lspRange `json:"targetSelectionRange"`
	}
	if json.Unmarshal(raw, &locations) != nil {
		return nil, false
	}
	var results []namedLocation
	for _, result := range locations {
		uri, pos := result.URI, result.Range.Start
		if result.TargetURI != "" {
			uri, pos = result.TargetURI, result.Selection.Start
		}
		path := fileURIPath(uri)
		if path == "" {
			continue
		}
		loc := goLocation{uri, pos}
		if i := slices.IndexFunc(query.fallback, func(candidate namedLocation) bool { return candidate.goLocation == loc }); i >= 0 {
			results = append(results, query.fallback[i])
		} else {
			label := locationIdentifier(path, docs[path], pos)
			results = append(results, namedLocation{label, loc})
		}
	}
	return orderedLocations(results), true
}

func locationIdentifier(path string, doc lspDocument, pos lspPosition) string {
	text := doc.Text
	if doc.URI == "" {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 2<<20 {
			return ""
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		text = string(content)
	}
	offset, ok := offsetAt(text, pos)
	if !ok {
		return ""
	}
	end := strings.IndexFunc(text[offset:], func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	if end < 0 {
		end = len(text) - offset
	}
	return text[offset : offset+end]
}

func locationTitle(location namedLocation, root string) string {
	path := fileURIPath(location.uri)
	file := filepath.Base(path)
	if relative, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(relative) {
		file = relative
	}
	position := file + ":" + strconv.Itoa(location.position.Line+1)
	if location.label == "" {
		return position
	}
	return location.label + " · " + position
}
