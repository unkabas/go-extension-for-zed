package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"
	"unicode"
)

func structureActions(analysis *goAnalysis, options clientOptions) []goAction {
	var actions []goAction
	for _, decl := range analysis.active.ast.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range group.Specs {
			spec, ok := spec.(*ast.TypeSpec)
			if !ok || spec.Assign.IsValid() || spec.TypeParams != nil || spec.Name.Name == "_" {
				continue
			}
			literal, ok := spec.Type.(*ast.StructType)
			if !ok {
				continue
			}
			obj := analysis.info.Defs[spec.Name]
			if obj == nil {
				continue
			}
			structure, ok := obj.Type().Underlying().(*types.Struct)
			if !ok {
				continue
			}
			if action, ok := constructorAction(analysis, spec.Name, literal, structure, options); ok {
				actions = append(actions, action)
			}
			if action, ok := mapperAction(analysis, spec.Name, structure, options.show); ok {
				actions = append(actions, action)
			}
			if action, ok := jsonTagsAction(analysis, spec.Name, literal); ok {
				actions = append(actions, action)
			}
		}
	}
	return actions
}

func constructorAction(analysis *goAnalysis, anchor *ast.Ident, literal *ast.StructType, structure *types.Struct, options clientOptions) (goAction, bool) {
	name := "New" + exportedName(anchor.Name)
	if analysis.pkg.Scope().Lookup(name) != nil || structure.NumFields() == 0 {
		return goAction{}, false
	}
	selected := make(map[string]bool)
	if options.selection != nil {
		for _, field := range literal.Fields.List {
			for _, ident := range field.Names {
				span := analysis.active.span(analysis.files, ident)
				if beforePosition(span.Start, options.selection.End) && beforePosition(options.selection.Start, span.End) {
					selected[ident.Name] = true
				}
			}
		}
	}
	imports := newMethodImports(analysis, analysis.active)
	var parameters, fields []string
	used := map[string]bool{anchor.Name: true}
	for i := 0; i < structure.NumFields(); i++ {
		field := structure.Field(i)
		if field.Name() == "_" || len(selected) != 0 && !selected[field.Name()] {
			continue
		}
		t := field.Type()
		if !signatureAccessible(t, analysis.pkg) {
			return goAction{}, false
		}
		base := lowerIdentifier(field.Name())
		if !token.IsIdentifier(base) {
			base += "Value"
		}
		param := fakeMember(base, used)
		parameters = append(parameters, param+" "+types.TypeString(t, imports.qualify))
		fields = append(fields, "\t\t"+field.Name()+": "+param+",\n")
	}
	if len(fields) == 0 || imports.unavailable {
		return goAction{}, false
	}
	signature := name + "(" + strings.Join(parameters, ", ") + ") *" + anchor.Name
	code := "func " + signature + " {\n\treturn &" + anchor.Name + "{\n" + strings.Join(fields, "") + "\t}\n}\n"
	title := "Generate constructor " + name
	if len(selected) != 0 {
		title += " from selected fields"
	}
	action := declarationAction(analysis, anchor, title, signature, code, imports, options.show, 0)
	action.commandID = structCommand
	action.preview = code
	if len(selected) > 0 {
		action.selection = options.selection
		action.span = *options.selection
	}
	return action, true
}

func mapperAction(analysis *goAnalysis, anchor *ast.Ident, structure *types.Struct, open bool) (goAction, bool) {
	source := anchor.Name
	target := source + "DTO"
	if strings.HasSuffix(source, "DTO") {
		target = strings.TrimSuffix(source, "DTO")
	}
	obj, ok := analysis.pkg.Scope().Lookup(target).(*types.TypeName)
	if !ok || obj.IsAlias() {
		return goAction{}, false
	}
	named, ok := obj.Type().(*types.Named)
	if !ok || named.TypeParams().Len() != 0 {
		return goAction{}, false
	}
	destination, ok := named.Underlying().(*types.Struct)
	if !ok {
		return goAction{}, false
	}
	name := "map" + exportedName(source) + "To" + exportedName(target)
	if analysis.pkg.Scope().Lookup(name) != nil {
		return goAction{}, false
	}

	available := make(map[string]types.Type)
	for i := 0; i < structure.NumFields(); i++ {
		field := structure.Field(i)
		available[field.Name()] = field.Type()
	}
	var mapped, manual []string
	for i := 0; i < destination.NumFields(); i++ {
		field := destination.Field(i)
		if field.Name() == "_" {
			continue
		}
		if t := available[field.Name()]; t != nil && types.AssignableTo(t, field.Type()) {
			mapped = append(mapped, field.Name())
		} else {
			manual = append(manual, field.Name())
		}
	}
	if len(mapped) == 0 {
		return goAction{}, false
	}
	var code strings.Builder
	param := "src"
	if target == param {
		param = "source"
	}
	fmt.Fprintf(&code, "func %s(%s %s) %s {\n\treturn %s{\n", name, param, source, target, target)
	for _, field := range mapped {
		fmt.Fprintf(&code, "\t\t%s: %s.%s,\n", field, param, field)
	}
	for _, field := range manual {
		fmt.Fprintf(&code, "\t\t// TODO: map %s.\n", field)
	}
	code.WriteString("\t}\n}\n")
	detail := "Mapped fields: " + strings.Join(mapped, ", ")
	if len(manual) > 0 {
		detail += "\nFields to map manually: " + strings.Join(manual, ", ")
	}
	imports := newMethodImports(analysis, analysis.active)
	action := declarationAction(analysis, anchor, "Generate mapper "+source+" → "+target, detail, code.String(), imports, open, 0)
	action.commandID = structCommand
	action.preview = detail + "\n\n" + code.String()
	return action, true
}

func lowerIdentifier(name string) string {
	runes := []rune(name)
	for i, r := range runes {
		if i > 0 && (unicode.IsLower(r) || i+1 < len(runes) && unicode.IsLower(runes[i+1])) {
			break
		}
		runes[i] = unicode.ToLower(r)
	}
	return string(runes)
}

func jsonFieldName(name string) string {
	var out strings.Builder
	runes := []rune(name)
	for i, current := range runes {
		if i > 0 && unicode.IsUpper(current) {
			prev := runes[i-1]
			if unicode.IsLower(prev) || unicode.IsDigit(prev) ||
				unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				out.WriteRune('_')
			}
		}
		out.WriteRune(unicode.ToLower(current))
	}
	return out.String()
}

func jsonTagsAction(analysis *goAnalysis, anchor *ast.Ident, literal *ast.StructType) (goAction, bool) {
	counts := make(map[string]int)
	type tagCandidate struct {
		field *ast.Field
		key   string
		tag   string
	}
	var candidates []tagCandidate
	for _, field := range literal.Fields.List {
		raw := ""
		if field.Tag != nil {
			var err error
			raw, err = strconv.Unquote(field.Tag.Value)
			if err != nil {
				continue
			}
		}
		if existing, ok := reflect.StructTag(raw).Lookup("json"); ok {
			key, _, _ := strings.Cut(existing, ",")
			if key != "-" && key != "" {
				counts[strings.ToLower(key)]++
			} else if key == "" {
				for _, name := range field.Names {
					counts[strings.ToLower(name.Name)]++
				}
			}
			continue
		}
		if len(field.Names) != 1 || !field.Names[0].IsExported() || !wellFormedTag(raw) {
			for _, name := range field.Names {
				counts[strings.ToLower(name.Name)]++
			}
			continue
		}
		key := jsonFieldName(field.Names[0].Name)
		counts[strings.ToLower(key)]++
		candidates = append(candidates, tagCandidate{field, key, strings.TrimSpace(raw)})
	}

	action := goAction{commandID: structCommand, title: "Add JSON tags to " + anchor.Name,
		span: analysis.active.span(analysis.files, anchor), uri: analysis.active.doc.URI, quickFix: true}
	var preview []string
	for _, candidate := range candidates {
		if counts[strings.ToLower(candidate.key)] != 1 {
			continue
		}
		tag := strings.TrimSpace(candidate.tag + " json:" + strconv.Quote(candidate.key))
		escaped := "`" + tag + "`"
		if strings.ContainsRune(tag, '`') {
			escaped = strconv.Quote(tag)
		}
		if candidate.field.Tag == nil {
			position := analysis.active.position(analysis.files, candidate.field.Type.End())
			action.edits = append(action.edits, insertText(position, " "+escaped))
		} else {
			span := analysis.active.span(analysis.files, candidate.field.Tag)
			action.edits = append(action.edits, goTextEdit{span, escaped})
		}
		preview = append(preview, candidate.field.Names[0].Name+"  "+escaped)
	}
	action.preview = strings.Join(preview, "\n")
	action.detail = action.preview
	return action, len(action.edits) != 0
}

func wellFormedTag(text string) bool {
	for text = strings.TrimSpace(text); text != ""; text = strings.TrimSpace(text) {
		key, value, ok := strings.Cut(text, ":")
		if !ok || key == "" || strings.ContainsAny(key, " \"\t\n\r") || !strings.HasPrefix(value, "\"") {
			return false
		}
		quoted, err := strconv.QuotedPrefix(value)
		if err != nil {
			return false
		}
		text = value[len(quoted):]
		if text != "" && text[0] != ' ' {
			return false
		}
	}
	return true
}
