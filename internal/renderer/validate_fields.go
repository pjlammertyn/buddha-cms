package renderer

import (
	"fmt"
	"html/template"
	"sort"
	"strings"
	"text/template/parse"

	"buddha-cms/internal/content"
)

// TemplateValidationIssue describes a single validation error on a specific template line.
type TemplateValidationIssue struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
	Schema  string `json:"schema,omitempty"`
	Field   string `json:"field,omitempty"`
}

type valKind int

const (
	kindUnknown valKind = iota
	kindRootDetail
	kindRootOverview
	kindRootGeneric
	kindEntity
	kindEntitySlice
	kindEntitiesMap
	kindFieldsMap
	kindImagesMap
	kindRelationsMap
)

type valType struct {
	kind       valKind
	schemaName string
}

type fieldValidator struct {
	src            string
	schemas        []*content.Schema
	schemaByName   map[string]*content.Schema
	schemaByFolder map[string]*content.Schema
	fieldsBySchema map[string]map[string]content.SchemaField
	// relationsBySchema maps schemaName -> relationKey -> targetSchemaName
	// Includes both forward relation fields (by field name) and reverse backlinks (by other schema name & folder base).
	relationsBySchema map[string]map[string]string
	issues            []TemplateValidationIssue
}

func newFieldValidator(src string, schemas []*content.Schema) *fieldValidator {
	v := &fieldValidator{
		src:               src,
		schemas:           schemas,
		schemaByName:      make(map[string]*content.Schema, len(schemas)),
		schemaByFolder:    make(map[string]*content.Schema, len(schemas)),
		fieldsBySchema:    make(map[string]map[string]content.SchemaField, len(schemas)),
		relationsBySchema: make(map[string]map[string]string, len(schemas)),
	}

	for _, sc := range schemas {
		if sc == nil || sc.Name == "" {
			continue
		}
		v.schemaByName[sc.Name] = sc
		if fb := sc.FolderBase(); fb != "" {
			v.schemaByFolder[fb] = sc
		}
		fmap := make(map[string]content.SchemaField, len(sc.Fields))
		for _, f := range sc.Fields {
			if f.Name != "" {
				fmap[f.Name] = f
			}
		}
		v.fieldsBySchema[sc.Name] = fmap
		v.relationsBySchema[sc.Name] = make(map[string]string)
	}

	// Build forward relations and reverse backlinks across all schemas.
	for _, sc := range schemas {
		if sc == nil || sc.Name == "" || sc.IsSingleton() {
			continue
		}
		for _, f := range sc.Fields {
			rel := strings.TrimSpace(f.Relation)
			if rel == "" {
				continue
			}
			target := v.resolveSchemaRef(rel)
			if target == nil {
				continue
			}
			// Forward relation key on sc is the field name (e.g. "specialisms" on doctor)
			v.relationsBySchema[sc.Name][f.Name] = target.Name
			// Reverse backlink keys on target are sc.Name and sc.FolderBase() (e.g. "doctor", "doctors" on specialism)
			v.relationsBySchema[target.Name][sc.Name] = sc.Name
			if fb := sc.FolderBase(); fb != "" {
				v.relationsBySchema[target.Name][fb] = sc.Name
			}
		}
	}

	return v
}

func (v *fieldValidator) resolveSchemaRef(ref string) *content.Schema {
	key := strings.TrimSpace(ref)
	if sc, ok := v.schemaByName[key]; ok {
		return sc
	}
	if sc, ok := v.schemaByFolder[key]; ok {
		return sc
	}
	return nil
}

func (v *fieldValidator) lineForPos(pos parse.Pos) int {
	idx := int(pos)
	if idx < 0 {
		return 1
	}
	if idx > len(v.src) {
		idx = len(v.src)
	}
	return 1 + strings.Count(v.src[:idx], "\n")
}

func (v *fieldValidator) addIssue(pos parse.Pos, schemaName, fieldName, msg string) {
	line := v.lineForPos(pos)
	v.issues = append(v.issues, TemplateValidationIssue{
		Line:    line,
		Message: msg,
		Schema:  schemaName,
		Field:   fieldName,
	})
}

func (v *fieldValidator) rootTypeForTemplate(relPath string) valType {
	for _, sc := range v.schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if relPath == sc.DetailTemplate() {
			return valType{kind: kindRootDetail, schemaName: sc.Name}
		}
		if sc.Overview.Enabled && relPath == sc.OverviewTemplate() {
			return valType{kind: kindRootOverview, schemaName: sc.Name}
		}
	}
	return valType{kind: kindRootGeneric}
}

type walkScope struct {
	root valType
	dot  valType
	vars map[string]valType
}

func (s *walkScope) clone(newDot valType) *walkScope {
	cp := make(map[string]valType, len(s.vars))
	for k, val := range s.vars {
		cp[k] = val
	}
	return &walkScope{
		root: s.root,
		dot:  newDot,
		vars: cp,
	}
}

// validateTemplateSchemaFields walks the parsed template AST for baseName and validates all
// content type field, image, relation, and schema helper references against the active schemas.
func validateTemplateSchemaFields(parsed *template.Template, baseName, relPath, src string, schemas []*content.Schema) []TemplateValidationIssue {
	if parsed == nil || len(schemas) == 0 {
		return nil
	}
	v := newFieldValidator(src, schemas)
	rootType := v.rootTypeForTemplate(relPath)

	// Walk all parsed trees originating from this source file (including {{define "..."}} blocks),
	// skipping any external partials loaded via ParseFiles.
	seenTrees := make(map[*parse.Tree]bool)
	for _, tmpl := range parsed.Templates() {
		if tmpl == nil || tmpl.Tree == nil || tmpl.Tree.Root == nil {
			continue
		}
		if tmpl.Tree.ParseName != baseName {
			continue
		}
		if seenTrees[tmpl.Tree] {
			continue
		}
		seenTrees[tmpl.Tree] = true
		scope := &walkScope{
			root: rootType,
			dot:  rootType,
			vars: make(map[string]valType),
		}
		v.walkList(tmpl.Tree.Root, scope)
	}

	// Sort issues by line number for predictable, top-to-bottom reporting.
	sort.SliceStable(v.issues, func(i, j int) bool {
		return v.issues[i].Line < v.issues[j].Line
	})
	return v.issues
}

func (v *fieldValidator) walkList(list *parse.ListNode, scope *walkScope) {
	if list == nil {
		return
	}
	for _, node := range list.Nodes {
		v.walkNode(node, scope)
	}
}

func (v *fieldValidator) walkNode(node parse.Node, scope *walkScope) {
	if node == nil {
		return
	}
	switch n := node.(type) {
	case *parse.ListNode:
		v.walkList(n, scope)
	case *parse.ActionNode:
		t := v.evalPipe(n.Pipe, scope)
		if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
			for _, d := range n.Pipe.Decl {
				if len(d.Ident) > 0 {
					scope.vars[d.Ident[0]] = t
				}
			}
		}
	case *parse.IfNode:
		v.evalPipe(n.Pipe, scope)
		v.walkList(n.List, scope.clone(scope.dot))
		if n.ElseList != nil {
			v.walkList(n.ElseList, scope.clone(scope.dot))
		}
	case *parse.RangeNode:
		iterType := v.evalPipe(n.Pipe, scope)
		elemType := valType{kind: kindUnknown}
		if iterType.kind == kindEntitySlice {
			elemType = valType{kind: kindEntity, schemaName: iterType.schemaName}
		}
		bodyScope := scope.clone(elemType)
		if n.Pipe != nil {
			if len(n.Pipe.Decl) == 1 && len(n.Pipe.Decl[0].Ident) > 0 {
				bodyScope.vars[n.Pipe.Decl[0].Ident[0]] = elemType
			} else if len(n.Pipe.Decl) >= 2 && len(n.Pipe.Decl[1].Ident) > 0 {
				bodyScope.vars[n.Pipe.Decl[1].Ident[0]] = elemType
			}
		}
		v.walkList(n.List, bodyScope)
		if n.ElseList != nil {
			v.walkList(n.ElseList, scope.clone(scope.dot))
		}
	case *parse.WithNode:
		withType := v.evalPipe(n.Pipe, scope)
		bodyScope := scope.clone(withType)
		if n.Pipe != nil && len(n.Pipe.Decl) > 0 && len(n.Pipe.Decl[0].Ident) > 0 {
			bodyScope.vars[n.Pipe.Decl[0].Ident[0]] = withType
		}
		v.walkList(n.List, bodyScope)
		if n.ElseList != nil {
			v.walkList(n.ElseList, scope.clone(scope.dot))
		}
	case *parse.TemplateNode:
		if n.Pipe != nil {
			v.evalPipe(n.Pipe, scope)
		}
	}
}

func (v *fieldValidator) evalPipe(pipe *parse.PipeNode, scope *walkScope) valType {
	if pipe == nil {
		return valType{kind: kindUnknown}
	}
	var last valType
	for _, cmd := range pipe.Cmds {
		last = v.evalCommand(cmd, scope)
	}
	return last
}

func (v *fieldValidator) evalCommand(cmd *parse.CommandNode, scope *walkScope) valType {
	if cmd == nil || len(cmd.Args) == 0 {
		return valType{kind: kindUnknown}
	}

	// Recursively evaluate any nested parenthesized pipelines in arguments first.
	for _, arg := range cmd.Args {
		if subPipe, ok := arg.(*parse.PipeNode); ok {
			v.evalPipe(subPipe, scope)
		}
	}

	first := cmd.Args[0]

	// 1. Function calls: optionLabel, schemaTitle, schemaSearchURL, schemaSearchTitle, index
	if ident, ok := first.(*parse.IdentifierNode); ok {
		switch ident.Ident {
		case "optionLabel":
			// optionLabel "<schema>" "<field>" <value> <lang>
			if len(cmd.Args) >= 3 {
				if scArg, ok1 := cmd.Args[1].(*parse.StringNode); ok1 {
					if v.checkSchemaExists(scArg.Position(), scArg.Text, "optionLabel") {
						if fArg, ok2 := cmd.Args[2].(*parse.StringNode); ok2 {
							v.checkFieldExists(fArg.Position(), scArg.Text, fArg.Text)
						}
					}
				}
			}
			return valType{kind: kindUnknown}

		case "schemaTitle", "schemaSearchURL", "schemaSearchTitle":
			if len(cmd.Args) >= 2 {
				if scArg, ok := cmd.Args[1].(*parse.StringNode); ok {
					v.checkSchemaExists(scArg.Position(), scArg.Text, ident.Ident)
				}
			}
			return valType{kind: kindUnknown}

		case "index":
			// index <collection> "<key>"
			if len(cmd.Args) >= 3 {
				colType := v.evalArg(cmd.Args[1], scope)
				if keyNode, ok := cmd.Args[2].(*parse.StringNode); ok {
					switch colType.kind {
					case kindEntitiesMap:
						if v.checkSchemaExists(keyNode.Position(), keyNode.Text, "Entities") {
							return valType{kind: kindEntitySlice, schemaName: keyNode.Text}
						}
					case kindFieldsMap:
						v.checkFieldExists(keyNode.Position(), colType.schemaName, keyNode.Text)
					case kindImagesMap:
						v.checkImageFieldExists(keyNode.Position(), colType.schemaName, keyNode.Text)
					case kindRelationsMap:
						target := v.checkRelationExists(keyNode.Position(), colType.schemaName, keyNode.Text)
						if target != "" {
							return valType{kind: kindEntitySlice, schemaName: target}
						}
					}
				}
			}
			return valType{kind: kindUnknown}
		}

		// For other function calls (and, or, not, eq, len, component, dict, etc.),
		// evaluate remaining args so method/field accesses inside them are checked.
		for _, arg := range cmd.Args[1:] {
			v.evalArg(arg, scope)
		}
		return valType{kind: kindUnknown}
	}

	// 2. Method calls or field chains on `.`, `.Current`, `$var`, etc.
	switch n := first.(type) {
	case *parse.FieldNode:
		return v.evalFieldChain(n.Position(), scope.dot, n.Ident, cmd.Args[1:], scope)
	case *parse.VariableNode:
		base := scope.vars[n.Ident[0]]
		if n.Ident[0] == "$" {
			base = scope.root
		}
		if len(n.Ident) == 1 {
			return base
		}
		return v.evalFieldChain(n.Position(), base, n.Ident[1:], cmd.Args[1:], scope)
	case *parse.ChainNode:
		base := v.evalArg(n.Node, scope)
		return v.evalFieldChain(n.Position(), base, n.Field, cmd.Args[1:], scope)
	case *parse.DotNode:
		return scope.dot
	case *parse.PipeNode:
		return v.evalPipe(n, scope)
	}

	return valType{kind: kindUnknown}
}

func (v *fieldValidator) evalArg(arg parse.Node, scope *walkScope) valType {
	switch n := arg.(type) {
	case *parse.PipeNode:
		return v.evalPipe(n, scope)
	case *parse.FieldNode:
		return v.evalFieldChain(n.Position(), scope.dot, n.Ident, nil, scope)
	case *parse.VariableNode:
		base := scope.vars[n.Ident[0]]
		if n.Ident[0] == "$" {
			base = scope.root
		}
		if len(n.Ident) == 1 {
			return base
		}
		return v.evalFieldChain(n.Position(), base, n.Ident[1:], nil, scope)
	case *parse.ChainNode:
		base := v.evalArg(n.Node, scope)
		return v.evalFieldChain(n.Position(), base, n.Field, nil, scope)
	case *parse.DotNode:
		return scope.dot
	default:
		return valType{kind: kindUnknown}
	}
}

func (v *fieldValidator) evalFieldChain(pos parse.Pos, base valType, idents []string, callArgs []parse.Node, scope *walkScope) valType {
	cur := base
	for i, seg := range idents {
		isLast := i == len(idents)-1
		switch cur.kind {
		case kindRootDetail:
			switch seg {
			case "Current":
				cur = valType{kind: kindEntity, schemaName: cur.schemaName}
			case "Entities":
				cur = valType{kind: kindEntitiesMap}
			default:
				cur = valType{kind: kindUnknown}
			}

		case kindRootOverview:
			switch seg {
			case "Items":
				cur = valType{kind: kindEntitySlice, schemaName: cur.schemaName}
			case "Entities":
				cur = valType{kind: kindEntitiesMap}
			default:
				cur = valType{kind: kindUnknown}
			}

		case kindRootGeneric:
			if seg == "Entities" {
				cur = valType{kind: kindEntitiesMap}
			} else {
				cur = valType{kind: kindUnknown}
			}

		case kindEntitiesMap:
			if v.checkSchemaExists(pos, seg, "Entities") {
				cur = valType{kind: kindEntitySlice, schemaName: seg}
			} else {
				cur = valType{kind: kindUnknown}
			}

		case kindEntity:
			switch seg {
			case "Field":
				if isLast && len(callArgs) >= 1 {
					if strArg, ok := callArgs[0].(*parse.StringNode); ok {
						v.checkFieldExists(strArg.Position(), cur.schemaName, strArg.Text)
					}
				}
				cur = valType{kind: kindUnknown}
			case "Image":
				if isLast && len(callArgs) >= 1 {
					if strArg, ok := callArgs[0].(*parse.StringNode); ok {
						v.checkImageFieldExists(strArg.Position(), cur.schemaName, strArg.Text)
					}
				}
				cur = valType{kind: kindUnknown}
			case "Related":
				if isLast && len(callArgs) >= 1 {
					if strArg, ok := callArgs[0].(*parse.StringNode); ok {
						target := v.checkRelationExists(strArg.Position(), cur.schemaName, strArg.Text)
						if target != "" {
							cur = valType{kind: kindEntitySlice, schemaName: target}
							continue
						}
					}
				}
				cur = valType{kind: kindUnknown}
			case "Fields":
				cur = valType{kind: kindFieldsMap, schemaName: cur.schemaName}
			case "Images":
				cur = valType{kind: kindImagesMap, schemaName: cur.schemaName}
			case "Relations", "Backlinks":
				cur = valType{kind: kindRelationsMap, schemaName: cur.schemaName}
			default:
				cur = valType{kind: kindUnknown}
			}

		case kindFieldsMap:
			v.checkFieldExists(pos, cur.schemaName, seg)
			cur = valType{kind: kindUnknown}

		case kindImagesMap:
			v.checkImageFieldExists(pos, cur.schemaName, seg)
			cur = valType{kind: kindUnknown}

		case kindRelationsMap:
			target := v.checkRelationExists(pos, cur.schemaName, seg)
			if target != "" {
				cur = valType{kind: kindEntitySlice, schemaName: target}
			} else {
				cur = valType{kind: kindUnknown}
			}

		default:
			cur = valType{kind: kindUnknown}
		}
	}

	// Also evaluate any nested args in callArgs (in case of chained calls).
	for _, arg := range callArgs {
		if _, isPipe := arg.(*parse.PipeNode); !isPipe {
			v.evalArg(arg, scope)
		}
	}

	return cur
}

func (v *fieldValidator) checkSchemaExists(pos parse.Pos, schemaName, contextLabel string) bool {
	if _, ok := v.schemaByName[schemaName]; ok {
		return true
	}
	names := make([]string, 0, len(v.schemaByName))
	for name := range v.schemaByName {
		names = append(names, name)
	}
	sort.Strings(names)
	suggestion := formatSuggestion(schemaName, names)
	v.addIssue(pos, schemaName, "", fmt.Sprintf("unknown content type %q in %s%s (available: %s)", schemaName, contextLabel, suggestion, strings.Join(names, ", ")))
	return false
}

func (v *fieldValidator) checkFieldExists(pos parse.Pos, schemaName, fieldName string) {
	fmap, ok := v.fieldsBySchema[schemaName]
	if !ok {
		return
	}
	if _, exists := fmap[fieldName]; exists {
		return
	}
	names := make([]string, 0, len(fmap))
	for name := range fmap {
		names = append(names, name)
	}
	sort.Strings(names)
	suggestion := formatSuggestion(fieldName, names)
	v.addIssue(pos, schemaName, fieldName, fmt.Sprintf("unknown field %q on content type %q%s (available fields: %s)", fieldName, schemaName, suggestion, strings.Join(names, ", ")))
}

func (v *fieldValidator) checkImageFieldExists(pos parse.Pos, schemaName, fieldName string) {
	fmap, ok := v.fieldsBySchema[schemaName]
	if !ok {
		return
	}
	if f, exists := fmap[fieldName]; exists {
		if f.Type == "image" {
			return
		}
		v.addIssue(pos, schemaName, fieldName, fmt.Sprintf("field %q on content type %q has type %q, expected \"image\"", fieldName, schemaName, f.Type))
		return
	}
	imageNames := make([]string, 0)
	for name, f := range fmap {
		if f.Type == "image" {
			imageNames = append(imageNames, name)
		}
	}
	sort.Strings(imageNames)
	suggestion := formatSuggestion(fieldName, imageNames)
	if len(imageNames) == 0 {
		v.addIssue(pos, schemaName, fieldName, fmt.Sprintf("unknown image field %q on content type %q (this content type defines no image fields)", fieldName, schemaName))
		return
	}
	v.addIssue(pos, schemaName, fieldName, fmt.Sprintf("unknown image field %q on content type %q%s (available image fields: %s)", fieldName, schemaName, suggestion, strings.Join(imageNames, ", ")))
}

func (v *fieldValidator) checkRelationExists(pos parse.Pos, schemaName, relName string) string {
	rmap, ok := v.relationsBySchema[schemaName]
	if !ok {
		return ""
	}
	if target, exists := rmap[relName]; exists {
		return target
	}
	names := make([]string, 0, len(rmap))
	for name := range rmap {
		names = append(names, name)
	}
	sort.Strings(names)
	suggestion := formatSuggestion(relName, names)
	if len(names) == 0 {
		v.addIssue(pos, schemaName, relName, fmt.Sprintf("unknown relation %q on content type %q (this content type has no relations)", relName, schemaName))
		return ""
	}
	v.addIssue(pos, schemaName, relName, fmt.Sprintf("unknown relation %q on content type %q%s (available relations: %s)", relName, schemaName, suggestion, strings.Join(names, ", ")))
	return ""
}

func formatSuggestion(input string, candidates []string) string {
	best := ""
	bestDist := 999
	lower := strings.ToLower(input)
	for _, c := range candidates {
		d := levenshtein(lower, strings.ToLower(c))
		if d < bestDist {
			bestDist = d
			best = c
		}
	}
	maxDist := 2
	if len(input) >= 6 {
		maxDist = 3
	}
	if best != "" && bestDist > 0 && bestDist <= maxDist {
		return fmt.Sprintf(" — did you mean %q?", best)
	}
	return ""
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}
