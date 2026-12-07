package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

type fieldCandidate struct {
	name     *ast.Ident
	receiver ast.Expr
	value    ast.Expr
}

func fieldCandidates(file *ast.File) []fieldCandidate {
	var candidates []fieldCandidate
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			for _, element := range node.Elts {
				if keyValue, ok := element.(*ast.KeyValueExpr); ok {
					if name, ok := keyValue.Key.(*ast.Ident); ok && name.Name != "_" {
						candidates = append(candidates, fieldCandidate{name, node, keyValue.Value})
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok == token.ASSIGN && len(node.Lhs) == 1 && len(node.Rhs) == 1 {
				if selector, ok := node.Lhs[0].(*ast.SelectorExpr); ok {
					candidates = append(candidates, fieldCandidate{selector.Sel, selector.X, node.Rhs[0]})
				}
			}
		}
		return true
	})
	return candidates
}

func addFieldFixes(analysis *goAnalysis, candidates []fieldCandidate) []goAction {
	var fixes []goAction
	for _, candidate := range candidates {
		if fix, ok := candidateFix(candidate, analysis.pkg, analysis.info, analysis.files, analysis.buffers); ok {
			fix.span = analysis.active.span(analysis.files, candidate.name)
			fixes = append(fixes, fix)
		}
	}
	return fixes
}

func candidateFix(candidate fieldCandidate, pkg *types.Package, info *types.Info, files *token.FileSet, packageFiles map[string]goBuffer) (goAction, bool) {
	var fix goAction
	receiver := info.TypeOf(candidate.receiver)
	if receiver == nil {
		return fix, false
	}
	if pointer, ok := types.Unalias(receiver).(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	named, ok := types.Unalias(receiver).(*types.Named)
	if !ok || named.Obj().Pkg() != pkg || named.Obj().Parent() != pkg.Scope() || named.TypeParams().Len() != 0 {
		return fix, false
	}
	if _, ok := named.Underlying().(*types.Struct); !ok {
		return fix, false
	}
	if member, indices, _ := types.LookupFieldOrMethod(named, true, pkg, candidate.name.Name); member != nil || indices != nil {
		return fix, false
	}
	definition := packageFiles[files.PositionFor(named.Obj().Pos(), false).Filename]
	if definition.ast == nil {
		return fix, false
	}
	var declaration *ast.StructType
	ast.Inspect(definition.ast, func(node ast.Node) bool {
		if spec, ok := node.(*ast.TypeSpec); ok && info.Defs[spec.Name] == named.Obj() {
			declaration, _ = spec.Type.(*ast.StructType)
			return false
		}
		return declaration == nil
	})
	if declaration == nil {
		return fix, false
	}
	value := types.Default(info.TypeOf(candidate.value))
	if value == nil || value == types.Typ[types.UntypedNil] || value == types.Typ[types.Invalid] {
		return fix, false
	}
	typeText := types.TypeString(value, func(other *types.Package) string {
		if other == pkg {
			return ""
		}
		return other.Name()
	})
	resolved, err := types.Eval(files, pkg, declaration.Pos(), typeText)
	if err != nil || !resolved.IsType() || !types.Identical(value, resolved.Type) {
		return fix, false
	}
	position, text := fieldInsertion(files, definition.doc.Text, declaration.Fields, candidate.name.Name+" "+typeText)
	return goAction{
		commandID: addFieldCommand,
		title:     "Add " + candidate.name.Name + " " + typeText + " to " + named.Obj().Name(),
		uri:       definition.doc.URI,
		edits:     []goTextEdit{insertText(position, text)},
		quickFix:  true,
	}, true
}

func fieldInsertion(files *token.FileSet, content string, fields *ast.FieldList, field string) (lspPosition, string) {
	offset := files.Position(fields.Closing).Offset
	lineStart := strings.LastIndexByte(content[:offset], '\n') + 1
	if strings.TrimSpace(content[lineStart:offset]) == "" {
		indent := "\t"
		if len(fields.List) > 0 {
			first := files.Position(fields.List[0].Pos()).Offset
			before := content[strings.LastIndexByte(content[:first], '\n')+1 : first]
			if before != "" && strings.TrimSpace(before) == "" {
				indent = before
			}
		}
		return positionAt(content, lineStart), indent + field + "\n"
	}
	if count := len(fields.List); count > 0 {
		offset = files.Position(fields.List[count-1].End()).Offset
		return positionAt(content, offset), "; " + field
	}
	return positionAt(content, offset), " " + field + " "
}
