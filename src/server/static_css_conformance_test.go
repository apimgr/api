package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
	"golang.org/x/net/html"
)

type cssSource struct {
	name string
	text string
}

type cssDeclaration struct {
	property string
	value    string
	line     int
	offset   int
}

type cssRule struct {
	file        string
	line        int
	offset      int
	selector    string
	layer       string
	media       []string
	declarations []cssDeclaration
}

type cssFinding struct {
	file string
	line int
	rule string
}

type cssCatalog struct {
	classes   map[string]struct{}
	utilities map[string]struct{}
	owners   map[string]string
}

type cssThemeValue struct {
	value string
	where cssFinding
}

var (
	cssClassRE      = regexp.MustCompile(`\.([a-zA-Z_][a-zA-Z0-9_-]*)`)
	cssTokenRE      = regexp.MustCompile(`--[a-z][a-z0-9-]*`)
	cssColorRE      = regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|\b(?:rgb|rgba|hsl|hsla)\s*\(`)
	cssDimensionRE  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)(?:px|rem|em|ex|ch|lh|rlh|vh|vw|vmin|vmax|svh|svw|lvh|lvw|dvh|dvw|cqw|cqh|cqi|cqb|pt|pc|cm|mm|in|deg|rad|turn|ms|s)\b`)
	cssImportantRE  = regexp.MustCompile(`(?i)!\s*important\b`)
	cssNamedColorRE = regexp.MustCompile(`(?i)\b(?:black|silver|gray|grey|white|maroon|red|purple|fuchsia|green|lime|olive|yellow|navy|blue|teal|aqua|orange|rebeccapurple)\b`)
)

// TestCSSArchitectureAndTemplateConformance enforces AI.md PART 16's CSS gate
// against the exact embedded stylesheets and templates shipped by this server.
func TestCSSArchitectureAndTemplateConformance(t *testing.T) {
	root := cssProjectRoot(t)
	aiText, err := os.ReadFile(filepath.Join(root, "AI.md"))
	require.NoError(t, err)
	ideaText, err := os.ReadFile(filepath.Join(root, "IDEA.md"))
	require.NoError(t, err)
	catalog, validTokens, scaleTokens := buildCSSCatalog(string(aiText), string(ideaText))
	require.NotEmpty(t, catalog.classes, "AI.md must define CSS class catalogs")
	require.NotEmpty(t, validTokens, "AI.md must define CSS variable tokens")

	var findings []cssFinding
	stylesheets := embeddedProjectStylesheets(t, &findings)
	styledClasses := make(map[string]struct{})
	definedTokens := make(map[string]cssFinding)
	usedTokens := make(map[string]struct{})
	themeRules := make([]cssRule, 0)
	commonCSS := ""

	for _, stylesheet := range stylesheets {
		rules, tokenDefinitions, tokenUses, stylesheetFindings := lintStylesheet(stylesheet, catalog, validTokens)
		findings = append(findings, stylesheetFindings...)
		for name, finding := range tokenDefinitions {
			definedTokens[name] = finding
		}
		for name := range tokenUses {
			usedTokens[name] = struct{}{}
		}
		if filepath.Base(stylesheet.name) == "common.css" {
			themeRules = rules
			commonCSS = stylesheet.text
		}
		for _, className := range cssClassesFromStylesheet(stylesheet.text) {
			styledClasses[className] = struct{}{}
		}
	}

	for name, finding := range definedTokens {
		if _, ok := validTokens[name]; !ok {
			findings = append(findings, cssFinding{file: finding.file, line: finding.line, rule: "custom property " + name + " is outside the CSS Variable Reference, Additional tokens, component properties, and project tokens"})
		}
		if _, ok := usedTokens[name]; !ok {
			if _, exempt := scaleTokens[name]; !exempt {
				findings = append(findings, cssFinding{file: finding.file, line: finding.line, rule: "defined custom property " + name + " has no consumer"})
			}
		}
	}

	findings = append(findings, lintThemeContrast(themeRules, commonCSS)...)
	templateFindings, templateClasses := lintEmbeddedTemplates(t, catalog, styledClasses)
	findings = append(findings, templateFindings...)
	findings = append(findings, lintJavaScriptAndVendorFiles(t, root)...)
	findings = append(findings, lintTemplateTextAndButtons(t, root)...)
	for className, places := range templateClasses {
		if isUnstyledTemplateException(className) {
			continue
		}
		if _, ok := styledClasses[className]; !ok {
			for _, place := range places {
				if isStateClass(className) && place.stateValid {
					continue
				}
				findings = append(findings, cssFinding{file: place.file, line: place.line, rule: "template class " + className + " is not styled by a project stylesheet"})
			}
		}
	}

	sort.Slice(findings, func(i, j int) bool {
		if findings[i].file != findings[j].file {
			return findings[i].file < findings[j].file
		}
		if findings[i].line != findings[j].line {
			return findings[i].line < findings[j].line
		}
		return findings[i].rule < findings[j].rule
	})
	for _, finding := range findings {
		t.Errorf("%s:%d: %s", finding.file, finding.line, finding.rule)
	}
}

type templateClassLocation struct {
	file       string
	line       int
	stateValid bool
}

func cssProjectRoot(t *testing.T) string {
	t.Helper()
	_, sourceFile, _, ok := runtime.Caller(0)
	require.True(t, ok, "resolve the source location for AI.md and IDEA.md")
	if filepath.IsAbs(sourceFile) {
		return filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	}
	directory, err := os.Getwd()
	require.NoError(t, err)
	for range 6 {
		if _, err := os.Stat(filepath.Join(directory, "AI.md")); err == nil {
			return directory
		}
		directory = filepath.Dir(directory)
	}
	t.Fatalf("could not locate project root for %s", sourceFile)
	return ""
}

func embeddedProjectStylesheets(t *testing.T, findings *[]cssFinding) []cssSource {
	t.Helper()
	allowed := map[string]struct{}{
		"static/css/common.css": {}, "static/css/components.css": {},
		"static/css/public.css": {}, "static/css/admin.css": {},
	}
	exemptGenerated := map[string]struct{}{
		"static/css/runtime.css": {}, "static/css/swagger-theme.css": {},
		"static/css/graphql-theme.css": {},
	}
	var names []string
	err := fs.WalkDir(staticFS, "static", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".css") || strings.Contains(name, "/vendor/") {
			return nil
		}
		if strings.HasPrefix(name, "static/vendor/") {
			return nil
		}
		if _, ok := exemptGenerated[name]; ok {
			return nil
		}
		if _, ok := allowed[name]; !ok {
			*findings = append(*findings, cssFinding{file: name, line: 1, rule: "project stylesheet is outside the AI.md allowed file list"})
		}
		names = append(names, name)
		return nil
	})
	require.NoError(t, err)
	sort.Strings(names)
	present := make(map[string]struct{}, len(names))
	for _, name := range names {
		present[name] = struct{}{}
	}
	for _, required := range []string{"static/css/common.css", "static/css/components.css", "static/css/public.css"} {
		if _, ok := present[required]; !ok {
			*findings = append(*findings, cssFinding{file: required, line: 1, rule: "required project stylesheet is not embedded"})
		}
	}

	stylesheets := make([]cssSource, 0, len(names))
	for _, name := range names {
		data, readErr := staticFS.ReadFile(name)
		require.NoError(t, readErr, "read embedded stylesheet %s", name)
		stylesheets = append(stylesheets, cssSource{name: name, text: string(data)})
	}
	return stylesheets
}

func lintStylesheet(source cssSource, catalog cssCatalog, validTokens map[string]struct{}) ([]cssRule, map[string]cssFinding, map[string]struct{}, []cssFinding) {
	var findings []cssFinding
	rules := make([]cssRule, 0, 128)
	definitions := make(map[string]cssFinding)
	uses := make(map[string]struct{})
	parser := css.NewParser(parse.NewInput(strings.NewReader(source.text)), false)
	currentLayer := ""
	currentSelector := ""
	currentRule := -1
	currentMedia := make([]string, 0, 2)
	type atRuleContext struct {
		name  string
		layer string
		media []string
	}
	var atRules []atRuleContext
	layerOrderCount := 0
	firstRuleSeen := false
	firstLayerStatementLine := 0
	lineForOffset := func(offset int) int {
		if offset < 0 {
			offset = 0
		}
		if offset > len(source.text) {
			offset = len(source.text)
		}
		return 1 + bytes.Count([]byte(source.text[:offset]), []byte("\n"))
	}

	for {
		grammar, _, data := parser.Next()
		if grammar == css.ErrorGrammar {
			if err := parser.Err(); err != nil && !errors.Is(err, io.EOF) {
				findings = append(findings, cssFinding{file: source.name, line: lineForOffset(parser.Offset()), rule: "CSS parser: " + err.Error()})
			}
			break
		}
		values := parserValuesText(parser.Values())
		switch grammar {
		case css.AtRuleGrammar:
			name := strings.ToLower(strings.TrimSpace(string(data)))
			line := lineForOffset(sourceOccurrenceOffset(source.text, parser.Offset(), name))
			if name == "@layer" {
				layerOrderCount++
				order := strings.NewReplacer(" ", "", "\t", "", "\r", "", "\n", "").Replace(values)
				if order != "reset,tokens,base,components,pages,utilities" {
					findings = append(findings, cssFinding{file: source.name, line: line, rule: "cascade layer order must be reset, tokens, base, components, pages, utilities"})
				}
				if firstLayerStatementLine == 0 {
					firstLayerStatementLine = line
				}
				if firstRuleSeen {
					findings = append(findings, cssFinding{file: source.name, line: line, rule: "@layer ordering statement must precede stylesheet rules"})
				}
			}
		case css.BeginAtRuleGrammar:
			name := strings.ToLower(strings.TrimSpace(string(data)))
			atRules = append(atRules, atRuleContext{name: name, layer: currentLayer, media: append([]string(nil), currentMedia...)})
			if name == "@layer" {
				currentLayer = firstLayerName(values)
			}
			if name == "@media" {
				currentMedia = append(currentMedia, strings.ToLower(values))
			}
		case css.EndAtRuleGrammar:
			if len(atRules) > 0 {
				last := atRules[len(atRules)-1]
				atRules = atRules[:len(atRules)-1]
				currentLayer = last.layer
				currentMedia = last.media
			}
		case css.BeginRulesetGrammar:
			firstRuleSeen = true
			currentSelector = values
			if currentSelector == "" {
				currentSelector = strings.TrimSpace(string(data))
			}
			ruleOffset := sourceOccurrenceOffset(source.text, parser.Offset(), currentSelector)
			rules = append(rules, cssRule{file: source.name, line: lineForOffset(ruleOffset), offset: ruleOffset, selector: currentSelector, layer: currentLayer, media: append([]string(nil), currentMedia...)})
			currentRule = len(rules) - 1
			line := rules[currentRule].line
			if currentLayer == "" {
				findings = append(findings, cssFinding{file: source.name, line: line, rule: "qualified rule is outside a cascade layer"})
			}
			if err := lintSelector(source.name, line, currentSelector, currentLayer, catalog); err != "" {
				findings = append(findings, cssFinding{file: source.name, line: line, rule: err})
			}
			for _, className := range selectorClasses(currentSelector) {
				if _, ok := catalog.classes[className]; !ok && !strings.HasPrefix(className, "page-") {
					findings = append(findings, cssFinding{file: source.name, line: line, rule: "selector class ." + className + " is absent from the CSS and project component catalogs"})
				}
			}
		case css.DeclarationGrammar:
			property := strings.ToLower(strings.TrimSpace(string(data)))
			value := strings.TrimSpace(values)
			if currentRule < 0 {
				continue
			}
			rule := &rules[currentRule]
			declarationOffset := sourceOccurrenceOffset(source.text, parser.Offset(), property)
			line := lineForOffset(declarationOffset)
			rule.declarations = append(rule.declarations, cssDeclaration{property: property, value: value, line: lineForOffset(declarationOffset), offset: declarationOffset})
			if strings.HasPrefix(property, "--") {
				if _, exists := definitions[property]; !exists {
					definitions[property] = cssFinding{file: source.name, line: line}
				}
				if currentLayer != "tokens" && (currentLayer != "pages" || !validCustomPropertyName(property, catalog)) {
					findings = append(findings, cssFinding{file: source.name, line: line, rule: "custom property " + property + " must be defined in the tokens layer"})
				}
				if _, ok := validTokens[property]; !ok && !validCustomPropertyName(property, catalog) {
					findings = append(findings, cssFinding{file: source.name, line: line, rule: "custom property " + property + " is not in the AI.md token reference or an allowed component/project token form"})
				}
			}
			for _, token := range cssTokenRE.FindAllString(value, -1) {
				uses[token] = struct{}{}
				if _, ok := validTokens[token]; !ok && !validCustomPropertyName(token, catalog) {
					findings = append(findings, cssFinding{file: source.name, line: line, rule: "var() references unknown token " + token})
				}
			}
			findings = append(findings, lintDeclaration(source.name, rule, rule.selector, currentLayer, currentMedia, property, value, catalog)...)
		case css.EndRulesetGrammar:
			currentRule = -1
		}
	}

	if layerOrderCount > 0 && filepath.Base(source.name) != "common.css" {
		findings = append(findings, cssFinding{file: source.name, line: firstLayerStatementLine, rule: "cascade layer order must be declared only in common.css"})
	}
	if filepath.Base(source.name) == "common.css" {
		if layerOrderCount != 1 {
			findings = append(findings, cssFinding{file: source.name, line: 1, rule: "common.css must declare the cascade layer order exactly once"})
		}
		if firstLayerStatementLine != 1 {
			findings = append(findings, cssFinding{file: source.name, line: 1, rule: "cascade layer order must be declared at the top of common.css"})
		}
	}
	return rules, definitions, uses, findings
}

func parserValuesText(values []css.Token) string {
	var builder strings.Builder
	for _, value := range values {
		builder.Write(value.Data)
	}
	return builder.String()
}

func sourceOccurrenceOffset(source string, end int, value string) int {
	if end < 0 {
		end = 0
	}
	if end > len(source) {
		end = len(source)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return end
	}
	if index := strings.LastIndex(source[:end], value); index >= 0 {
		return index
	}
	return end
}

func firstLayerName(value string) string {
	value = strings.TrimSpace(value)
	if index := strings.IndexByte(value, ','); index >= 0 {
		value = value[:index]
	}
	if index := strings.IndexAny(value, " \t\r\n"); index >= 0 {
		value = value[:index]
	}
	return strings.Trim(value, ".")
}

func lintSelector(file string, line int, selector, layer string, catalog cssCatalog) string {
	clean := stripSelectorBrackets(selector)
	if strings.Contains(clean, "#") {
		return "ID selectors are forbidden"
	}
	classes := selectorClasses(selector)
	if hasClassWord(strings.Join(classes, " "), "btn") {
		allowedButtonClasses := map[string]struct{}{"btn": {}, "btn-primary": {}, "btn-secondary": {}, "btn-danger": {}, "btn-ghost": {}, "btn-icon": {}, "btn-sm": {}, "btn-lg": {}, "btn-xl": {}, "btn--block": {}}
		for _, className := range classes {
			if _, ok := allowedButtonClasses[className]; !ok {
				return "feature class ." + className + " may not be styled on .btn"
			}
		}
	}
	pageHook := false
	for _, className := range selectorClasses(selector) {
		if className == "btn-success" || className == "btn-warning" || className == "btn-info" || className == "btn-green" {
			return "forbidden button color variant selector ." + className
		}
		pageHook = pageHook || isPageHookClass(className, catalog)
	}
	if pageHook && layer != "pages" {
		return "page-hook selectors are allowed only in the pages layer"
	}
	if layer == "base" && len(selectorClasses(selector)) > 0 {
		return "base layer is limited to bare element selectors"
	}
	if layer == "components" {
		for _, part := range splitCSSList(selector) {
			a, b, c := selectorSpecificity(part)
			if a > 0 || b > 4 || (b == 4 && c > 1) {
				return fmt.Sprintf("components selector specificity (%d,%d,%d) exceeds (0,4,1)", a, b, c)
			}
			if issue := lintComponentOwnership(part, catalog); issue != "" {
				return issue
			}
		}
	}
	if layer == "pages" && len(selectorClasses(selector)) > 0 && !pageHook {
		return "pages layer must compose shared components through custom properties, not style component selectors"
	}
	if layer == "utilities" {
		for _, className := range selectorClasses(selector) {
			if _, ok := catalog.utilities[className]; !ok {
				return "utilities layer contains non-utility class ." + className
			}
		}
	}
	return ""
}

func lintComponentOwnership(selector string, catalog cssCatalog) string {
	navigationSelector := regexp.MustCompile(`\s*~\s*`).ReplaceAllString(strings.Join(strings.Fields(selector), " "), "~")
	if navigationSelector == ".nav-checkbox:focus-visible~.site-header .nav-toggle" {
		return ""
	}
	compounds := splitSelectorCompounds(selector)
	if len(compounds) < 2 {
		return ""
	}
	parentClasses := selectorClasses(strings.Join(compounds[:len(compounds)-1], " "))
	subject := strings.TrimSpace(compounds[len(compounds)-1])
	subjectClasses := selectorClasses(subject)
	for _, parent := range parentClasses {
		parentOwner := catalog.owners[parent]
		if parentOwner == "" {
			continue
		}
		for _, subjectClass := range subjectClasses {
			subjectOwner := catalog.owners[subjectClass]
			if subjectOwner != "" && subjectOwner != parentOwner {
				return "component selector styles a class owned by another component: ." + subjectClass
			}
		}
		element := selectorSubjectElement(subject)
		if element != "" && !componentMayOwnElement(parent, element) {
			return "component selector styles a bare element outside its owned elements: " + element
		}
	}
	return ""
}

func componentMayOwnElement(component, element string) bool {
	if component == "site-footer" && (element == "p" || element == "a") {
		return true
	}
	allowed := map[string]map[string]struct{}{
		"info-list":  {"dt": {}, "dd": {}},
		"data-table": {"th": {}, "td": {}},
		"toggle":     {"input": {}, "label": {}},
		"code-block": {"pre": {}, "code": {}},
	}
	_, ok := allowed[component][element]
	return ok
}

func selectorSubjectElement(selector string) string {
	selector = stripSelectorBrackets(selector)
	selector = regexp.MustCompile(`(?:::{1,2}|:[a-zA-Z-]+(?:\([^)]*\))?)`).ReplaceAllString(selector, " ")
	selector = regexp.MustCompile(`\.[a-zA-Z_][a-zA-Z0-9_-]*|#[a-zA-Z_][a-zA-Z0-9_-]*`).ReplaceAllString(selector, " ")
	selector = strings.TrimSpace(selector)
	if selector == "" || strings.ContainsAny(selector, "*+>~ ") {
		return ""
	}
	if regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`).MatchString(selector) {
		return strings.ToLower(selector)
	}
	return ""
}

func selectorSpecificity(selector string) (int, int, int) {
	return calculateSelectorSpecificity(selector)
}

func calculateSelectorSpecificity(selector string) (int, int, int) {
	a, b, c := 0, 0, 0
	for index := 0; index < len(selector); {
		switch selector[index] {
		case '#':
			if end := consumeCSSIdentifier(selector, index+1); end > index+1 {
				a++
				index = end
				continue
			}
		case '.':
			if end := consumeCSSIdentifier(selector, index+1); end > index+1 {
				b++
				index = end
				continue
			}
		case '[':
			if end := balancedBracketEnd(selector, index); end >= 0 {
				b++
				index = end + 1
				continue
			}
		case ':':
			pseudoElements := strings.HasPrefix(selector[index:], "::")
			nameStart := index + 1
			if pseudoElements {
				nameStart++
			}
			nameEnd := consumeCSSIdentifier(selector, nameStart)
			if nameEnd == nameStart {
				index++
				continue
			}
			name := strings.ToLower(selector[nameStart:nameEnd])
			functional := nameEnd < len(selector) && selector[nameEnd] == '('
			if !functional {
				if pseudoElements {
					c++
				} else {
					b++
				}
				index = nameEnd
				continue
			}
			end := balancedParenEnd(selector, nameEnd)
			if end < 0 {
				index = nameEnd + 1
				continue
			}
			arguments := selector[nameEnd+1 : end]
			if pseudoElements {
				c++
				if name == "slotted" {
					moreA, moreB, moreC := calculateSelectorSpecificity(arguments)
					addSpecificity(&a, &b, &c, moreA, moreB, moreC)
				}
			} else {
				switch name {
				case "where":
				case "is", "not", "has":
					moreA, moreB, moreC := maxSelectorListSpecificity(arguments)
					addSpecificity(&a, &b, &c, moreA, moreB, moreC)
				case "nth-child", "nth-last-child":
					b++
					if match := regexp.MustCompile(`(?i)\s+of\s+(.+)$`).FindStringSubmatch(arguments); len(match) == 2 {
						moreA, moreB, moreC := maxSelectorListSpecificity(match[1])
						addSpecificity(&a, &b, &c, moreA, moreB, moreC)
					}
				case "host", "host-context":
					b++
					moreA, moreB, moreC := maxSelectorListSpecificity(arguments)
					addSpecificity(&a, &b, &c, moreA, moreB, moreC)
				default:
					b++
				}
			}
			index = end + 1
		default:
			if isCSSIdentifierStart(selector[index]) {
				end := consumeCSSIdentifier(selector, index)
				if end > index && (index == 0 || strings.ContainsRune(" \t\r\n>+~, (|", rune(selector[index-1]))) {
					c++
				}
				index = end
				continue
			}
		}
		index++
	}
	return a, b, c
}

func maxSelectorListSpecificity(selector string) (int, int, int) {
	maxA, maxB, maxC := 0, 0, 0
	for _, part := range splitCSSList(selector) {
		a, b, c := calculateSelectorSpecificity(strings.TrimSpace(part))
		if a > maxA || a == maxA && (b > maxB || b == maxB && c > maxC) {
			maxA, maxB, maxC = a, b, c
		}
	}
	return maxA, maxB, maxC
}

func addSpecificity(a, b, c *int, additionalA, additionalB, additionalC int) {
	*a += additionalA
	*b += additionalB
	*c += additionalC
}

func consumeCSSIdentifier(value string, start int) int {
	index := start
	for index < len(value) && (isCSSIdentifierStart(value[index]) || value[index] >= '0' && value[index] <= '9') {
		index++
	}
	return index
}

func isCSSIdentifierStart(value byte) bool {
	return value == '_' || value == '-' || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= 0x80
}

func balancedBracketEnd(value string, open int) int {
	quote := byte(0)
	for index := open + 1; index < len(value); index++ {
		if quote != 0 {
			if value[index] == quote && (index == 0 || value[index-1] != '\\') {
				quote = 0
			}
			continue
		}
		switch value[index] {
		case '\'', '"':
			quote = value[index]
		case ']':
			return index
		}
	}
	return -1
}

func balancedParenEnd(value string, open int) int {
	depth := 0
	for index := open; index < len(value); index++ {
		switch value[index] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return -1
}

func splitSelectorCompounds(selector string) []string {
	var compounds []string
	start := 0
	parenDepth, bracketDepth := 0, 0
	quote := byte(0)
	flush := func(end int) {
		if compound := strings.TrimSpace(selector[start:end]); compound != "" {
			compounds = append(compounds, compound)
		}
	}
	for index := 0; index < len(selector); index++ {
		char := selector[index]
		if quote != 0 {
			if char == quote && (index == 0 || selector[index-1] != '\\') {
				quote = 0
			}
			continue
		}
		switch char {
		case '\'', '"':
			quote = char
		case '(':
			parenDepth++
		case ')':
			parenDepth--
		case '[':
			bracketDepth++
		case ']':
			bracketDepth--
		case '>', '+', '~':
			if parenDepth == 0 && bracketDepth == 0 {
				flush(index)
				start = index + 1
			}
		case ' ', '\t', '\r', '\n':
			if parenDepth == 0 && bracketDepth == 0 {
				flush(index)
				for index+1 < len(selector) && strings.ContainsRune(" \t\r\n", rune(selector[index+1])) {
					index++
				}
				start = index + 1
			}
		}
	}
	flush(len(selector))
	return compounds
}

func splitCSSList(value string) []string {
	var parts []string
	start := 0
	parenDepth, bracketDepth := 0, 0
	for index, char := range value {
		switch char {
		case '(':
			parenDepth++
		case ')':
			parenDepth--
		case '[':
			bracketDepth++
		case ']':
			bracketDepth--
		case ',':
			if parenDepth == 0 && bracketDepth == 0 {
				parts = append(parts, strings.TrimSpace(value[start:index]))
				start = index + 1
			}
		}
	}
	if tail := strings.TrimSpace(value[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func selectorClasses(selector string) []string {
	selector = stripSelectorBrackets(selector)
	matches := cssClassRE.FindAllStringSubmatch(selector, -1)
	classes := make([]string, 0, len(matches))
	seen := make(map[string]struct{})
	for _, match := range matches {
		name := match[1]
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		classes = append(classes, name)
	}
	return classes
}

func stripSelectorBrackets(selector string) string {
	var builder strings.Builder
	depth := 0
	quote := byte(0)
	for index := 0; index < len(selector); index++ {
		char := selector[index]
		if quote != 0 {
			if depth == 0 {
				builder.WriteByte(' ')
			}
			if char == quote && (index == 0 || selector[index-1] != '\\') {
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			quote = char
			if depth == 0 {
				builder.WriteByte(' ')
			}
			continue
		}
		if char == '[' {
			depth++
			builder.WriteByte(' ')
			continue
		}
		if char == ']' && depth > 0 {
			depth--
			builder.WriteByte(' ')
			continue
		}
		if depth == 0 {
			builder.WriteByte(char)
		}
	}
	return builder.String()
}

func lintDeclaration(file string, rule *cssRule, selector string, layer string, media []string, property string, value string, catalog cssCatalog) []cssFinding {
	var findings []cssFinding
	line := rule.declarations[len(rule.declarations)-1].line
	lowerValue := strings.ToLower(value)
	if cssImportantRE.MatchString(value) && (layer != "utilities" || !inAllowedImportantMedia(media)) {
		findings = append(findings, cssFinding{file: file, line: line, rule: "!important is allowed only in print and reduced-motion utilities"})
	}
	for _, function := range []string{"linear-gradient(", "radial-gradient(", "conic-gradient(", "repeating-linear-gradient(", "repeating-radial-gradient(", "repeating-conic-gradient("} {
		if strings.Contains(lowerValue, function) {
			findings = append(findings, cssFinding{file: file, line: line, rule: function + " is forbidden by the flat-control CSS rules"})
		}
	}
	if property == "transition" && regexp.MustCompile(`(?i)\ball\b`).MatchString(value) {
		findings = append(findings, cssFinding{file: file, line: line, rule: "transition: all is forbidden"})
	}
	if property == "transform" && (strings.Contains(selector, ":hover") || strings.Contains(selector, ":focus")) {
		findings = append(findings, cssFinding{file: file, line: line, rule: "transform is forbidden in hover and focus rules"})
	}
	if property == "inline-size" || property == "block-size" || property == "min-inline-size" || property == "max-inline-size" || property == "min-block-size" || property == "max-block-size" {
		findings = append(findings, cssFinding{file: file, line: line, rule: "use physical width/height sizing properties, not inline-size or block-size"})
	}
			if isPhysicalDirectionalProperty(property, value) {
		findings = append(findings, cssFinding{file: file, line: line, rule: "use logical properties for direction-dependent CSS"})
	}
	if layer != "tokens" && (cssColorRE.MatchString(value) || isLiteralNamedColor(property, value)) {
		findings = append(findings, cssFinding{file: file, line: line, rule: "literal color is allowed only in the tokens layer"})
	}
		pageShellHeight := selector == "body" && property == "min-height" && strings.EqualFold(strings.TrimSpace(value), "100dvh")
	dimensionValue := value
	if isDocumentedGridMinFallback(selector, property, value) {
		dimensionValue = regexp.MustCompile(`(?i)var\(\s*--grid-min\s*,\s*16rem\s*\)`).ReplaceAllString(dimensionValue, "var(--grid-min)")
	}
	if layer != "tokens" && !pageShellHeight && (cssDimensionRE.MatchString(" "+dimensionValue) || property == "font-size" && regexp.MustCompile(`(?i)^[0-9]+(?:\.[0-9]+)?\s*(?:%|small|medium|large|x-large|xx-large)$`).MatchString(value)) {
		findings = append(findings, cssFinding{file: file, line: line, rule: "literal size or duration is allowed only in the tokens layer"})
	}
	if layer == "reset" && property != "box-sizing" && property != "margin" && property != "padding" {
		findings = append(findings, cssFinding{file: file, line: line, rule: "reset layer is limited to box sizing, margin, and padding resets"})
	}
	if property == "inset" {
		findings = append(findings, cssFinding{file: file, line: line, rule: "write inset with inset-block and inset-inline logical properties"})
	}
	if layer == "pages" && strings.Contains(rule.selector, ".page-") {
		allowedPageProperties := map[string]struct{}{
			"--stack-gap": {}, "--cluster-gap": {}, "--grid-min": {},
			"grid-template-areas": {}, "grid-area": {},
		}
		if _, ok := allowedPageProperties[property]; !ok && (!strings.HasPrefix(property, "--") || !validCustomPropertyName(property, catalog)) {
			findings = append(findings, cssFinding{file: file, line: line, rule: "page-hook rules may set only documented layout custom properties, grid-template-areas, or grid-area"})
		}
	}
	return findings
}

func isDocumentedGridMinFallback(selector string, property string, value string) bool {
	if property != "grid-template-columns" || !regexp.MustCompile(`(?i)var\(\s*--grid-min\s*,\s*16rem\s*\)`).MatchString(value) {
		return false
	}
	classes := make(map[string]struct{})
	for _, className := range selectorClasses(selector) {
		classes[className] = struct{}{}
	}
	for _, className := range []string{"grid", "tool-grid", "result-list--grid"} {
		if _, ok := classes[className]; ok {
			return true
		}
	}
	return false
}

func inAllowedImportantMedia(media []string) bool {
	for _, item := range media {
		if strings.Contains(item, "print") || strings.Contains(item, "prefers-reduced-motion") {
			return true
		}
	}
	return false
}

func isPhysicalDirectionalProperty(property, value string) bool {
	if property == "left" || property == "right" || property == "top" || property == "bottom" || property == "float" || property == "clear" {
		return true
	}
	if property == "text-align" && (strings.EqualFold(value, "left") || strings.EqualFold(value, "right")) {
		return true
	}
	for _, prefix := range []string{"margin", "padding", "border"} {
		for _, direction := range []string{"left", "right"} {
			if property == prefix+"-"+direction || strings.HasPrefix(property, prefix+"-"+direction+"-") {
				return true
			}
		}
	}
	return property == "border-top-left-radius" || property == "border-top-right-radius" || property == "border-bottom-left-radius" || property == "border-bottom-right-radius"
}

func isLiteralNamedColor(property, value string) bool {
	if property != "color" && property != "background" && property != "background-color" && !strings.HasPrefix(property, "border") && property != "outline-color" && property != "text-decoration-color" && property != "fill" && property != "stroke" {
		return false
	}
	return cssNamedColorRE.MatchString(value)
}

func validCustomPropertyName(name string, catalog cssCatalog) bool {
	for className := range catalog.classes {
		if strings.HasPrefix(name, "--"+className+"-") {
			return true
		}
	}
	return strings.HasPrefix(name, "--component-") || strings.HasPrefix(name, "--api-")
}

func buildCSSCatalog(ai, idea string) (cssCatalog, map[string]struct{}, map[string]struct{}) {
	catalog := cssCatalog{classes: make(map[string]struct{}), utilities: make(map[string]struct{}), owners: make(map[string]string)}
	for _, section := range []string{"Layout primitives", "Utilities", "Component catalog", "Shared Patterns: Search, Results, Pagination, Stats, Tags, Progress", "Feature components and exempt CSS"} {
		text := markdownSubsection(ai, section)
		for _, className := range cssClassesIn(text) {
			catalog.classes[className] = struct{}{}
			if section == "Utilities" {
				catalog.utilities[className] = struct{}{}
			}
		}
	}
	for _, className := range []string{"theme-dark", "theme-light", "theme-auto"} {
		catalog.classes[className] = struct{}{}
	}
	for _, className := range []string{
		"btn", "btn-primary", "btn-secondary", "btn-danger", "btn-ghost", "btn-icon", "btn--block", "btn-sm", "btn-lg", "btn-xl",
		"alert", "alert-info", "alert-success", "alert-warning", "alert-error",
		"badge-ok", "badge-warning", "badge-error", "badge-info", "badge-neutral", "badge-production", "badge-development", "badge-debug",
		"toast-success", "toast-info", "toast-warning", "toast-error",
		"site-banner-info", "site-banner-warning", "site-banner-error", "site-banner-success",
		"update-banner", "offline-indicator", "spinner",
	} {
		catalog.classes[className] = struct{}{}
	}
	for _, match := range regexp.MustCompile(`\.(mt|mb|gap)-\{([^}]+)\}`).FindAllStringSubmatch(markdownSubsection(ai, "Utilities"), -1) {
		for _, step := range strings.Split(match[2], ",") {
			className := match[1] + "-" + strings.TrimSpace(step)
			catalog.classes[className] = struct{}{}
			catalog.utilities[className] = struct{}{}
		}
	}
	for _, row := range markdownTableRows(markdownSubsection(ai, "Class name map")) {
		cells := cssMarkdownTableCells(row)
		if len(cells) < 2 {
			continue
		}
		for _, className := range cssClassesIn(cells[1]) {
			catalog.classes[className] = struct{}{}
		}
	}
	for _, row := range markdownTableRows(markdownSubsection(ai, "Component catalog")) {
		cells := cssMarkdownTableCells(row)
		if len(cells) < 5 || strings.EqualFold(cells[0], "Component") {
			continue
		}
		owner := strings.TrimSpace(cells[0])
		bases := cssClassesIn(cells[1])
		for _, className := range bases {
			catalog.owners[className] = owner
		}
		if len(bases) > 0 {
			root := bases[0]
			for _, variant := range strings.Split(cells[2], ",") {
				variant = strings.TrimSpace(variant)
				if fields := strings.Fields(variant); len(fields) > 0 {
					variant = fields[0]
				}
				if strings.HasPrefix(variant, "-") {
					className := root + variant
					catalog.classes[className] = struct{}{}
					catalog.owners[className] = owner
				}
			}
			for _, size := range strings.FieldsFunc(cells[3], func(char rune) bool { return char == ',' || char == ' ' || char == '`' }) {
				if size != "none" && size != "" {
					className := root + "-" + size
					catalog.classes[className] = struct{}{}
					catalog.owners[className] = owner
				}
			}
		}
	}
	projectComponents := markdownSubsection(idea, "UI components")
	for _, row := range markdownTableRows(projectComponents) {
		cells := cssMarkdownTableCells(row)
		if len(cells) < 2 || strings.EqualFold(cells[0], "Component") {
			continue
		}
		owner := "project:" + strings.TrimSpace(cells[0])
		for _, cell := range cells[1:] {
			for _, className := range cssClassesIn(cell) {
				catalog.classes[className] = struct{}{}
				catalog.owners[className] = owner
			}
		}
	}
	validTokens := make(map[string]struct{})
	for _, section := range []string{"CSS Variable Reference", "Additional tokens", "CSS — Font Family Variables"} {
		for _, token := range cssTokenRE.FindAllString(markdownSubsection(ai, section), -1) {
			validTokens[token] = struct{}{}
		}
	}
	scaleTokens := make(map[string]struct{})
	for token := range validTokens {
		if strings.HasPrefix(token, "--space-") || strings.HasPrefix(token, "--radius-") || strings.HasPrefix(token, "--font-size-") || strings.HasPrefix(token, "--font-weight-") || strings.HasPrefix(token, "--line-height-") || strings.HasPrefix(token, "--size-") || strings.HasPrefix(token, "--icon-") || strings.HasPrefix(token, "--z-") || strings.HasPrefix(token, "--shadow-") || strings.HasPrefix(token, "--transition-") {
			scaleTokens[token] = struct{}{}
		}
	}
	return catalog, validTokens, scaleTokens
}

func markdownSubsection(document, heading string) string {
	lines := strings.Split(document, "\n")
	depth := 3
	if heading == "CSS Variable Reference" || heading == "CSS — Font Family Variables" {
		depth = 2
	}
	needle := strings.Repeat("#", depth) + " " + heading
	headingLine := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == needle {
			headingLine = index
		}
	}
	if headingLine < 0 {
		return ""
	}
	end := len(lines)
	for index := headingLine + 1; index < len(lines); index++ {
		trimmed := strings.TrimLeft(lines[index], "#")
		if len(trimmed) == len(lines[index]) || !strings.HasPrefix(trimmed, " ") {
			continue
		}
		if len(lines[index])-len(trimmed) <= depth {
			end = index
			break
		}
	}
	start := headingLine + 1
	return strings.Join(lines[start:end], "\n")
}

func markdownTableRows(text string) []string {
	var rows []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "|") && !strings.Contains(trimmed, "---") {
			rows = append(rows, trimmed)
		}
	}
	return rows
}

func cssMarkdownTableCells(row string) []string {
	row = strings.Trim(row, "|")
	parts := strings.Split(row, "|")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return parts
}

func cssClassesIn(text string) []string {
	matches := cssClassRE.FindAllStringSubmatch(text, -1)
	classes := make([]string, 0, len(matches))
	seen := make(map[string]struct{})
	for _, match := range matches {
		if _, ok := seen[match[1]]; ok {
			continue
		}
		seen[match[1]] = struct{}{}
		classes = append(classes, match[1])
	}
	return classes
}

func lintEmbeddedTemplates(t *testing.T, catalog cssCatalog, styledClasses map[string]struct{}) ([]cssFinding, map[string][]templateClassLocation) {
	t.Helper()
	var findings []cssFinding
	classLocations := make(map[string][]templateClassLocation)
	err := fs.WalkDir(templatesFS, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(name), ".tmpl") {
			return nil
		}
		data, readErr := templatesFS.ReadFile(name)
		if readErr != nil {
			return readErr
		}
		filename := name
		parseData := stripGoActionsForHTML(data)
		tokenizer := html.NewTokenizer(bytes.NewReader(parseData))
		inNonJSONScript := false
		offsetCursor := 0
		for {
			tokenType := tokenizer.Next()
			if tokenType == html.ErrorToken {
				if err := tokenizer.Err(); err != nil && !errors.Is(err, io.EOF) {
					findings = append(findings, cssFinding{file: filename, line: 1, rule: "HTML parser: " + err.Error()})
				}
				break
			}
			raw := tokenizer.Raw()
			start := offsetCursor
			offsetCursor += len(raw)
			line := 1 + bytes.Count(data[:start], []byte("\n"))
			token := tokenizer.Token()
			if token.Type == html.StartTagToken && token.Data == "style" {
				findings = append(findings, cssFinding{file: filename, line: line, rule: "HTML templates may not contain style elements"})
			}
			if token.Type == html.StartTagToken && token.Data == "script" {
				typeValue := ""
				hasSource := false
				for _, attribute := range token.Attr {
					if strings.EqualFold(attribute.Key, "type") {
						typeValue = strings.ToLower(strings.TrimSpace(attribute.Val))
					}
					if strings.EqualFold(attribute.Key, "src") && attribute.Val != "" {
						hasSource = true
					}
				}
				inNonJSONScript = typeValue != "application/json" && typeValue != "application/ld+json"
				if !hasSource && inNonJSONScript {
					findings = append(findings, cssFinding{file: filename, line: line, rule: "inline script code is forbidden in HTML templates"})
				}
			}
			if token.Type == html.EndTagToken && token.Data == "script" {
				inNonJSONScript = false
			}
			for _, attribute := range token.Attr {
				key := strings.ToLower(attribute.Key)
				if key == "style" {
					findings = append(findings, cssFinding{file: filename, line: line, rule: "inline style attributes are forbidden in HTML templates"})
				}
				if strings.HasPrefix(key, "on") && len(key) > 2 {
					findings = append(findings, cssFinding{file: filename, line: line, rule: "inline event handlers are forbidden in HTML templates"})
				}
				if key != "class" {
					continue
				}
				classes := templateClassNames(attribute.Val)
				hasStyledSibling := false
				for _, sibling := range classes {
					if _, ok := styledClasses[sibling]; ok {
						hasStyledSibling = true
						break
					}
				}
				for _, className := range classes {
					classLocations[className] = append(classLocations[className], templateClassLocation{file: filename, line: line, stateValid: isStateClass(className) && hasStyledSibling})
					if isPageHookClass(className, catalog) && token.Data != "body" && token.Data != "main" {
						findings = append(findings, cssFinding{file: filename, line: line, rule: "page-hook classes are allowed only on body or main"})
					}
					_, styled := styledClasses[className]
					if !catalogHasClass(catalog, className) && !styled && !isUnstyledTemplateException(className) && !isStateClass(className) {
						findings = append(findings, cssFinding{file: filename, line: line, rule: "template class " + className + " is absent from the CSS and project component catalogs"})
					}
					if isStateClass(className) && !styled && !hasStyledSibling && !strings.Contains(attribute.Val, "{{") {
						findings = append(findings, cssFinding{file: filename, line: line, rule: "state class " + className + " must accompany a styled class"})
					}
					if isPageHookClass(className, catalog) && isStructuralTag(token.Data) && len(strings.Fields(attribute.Val)) == 1 && token.Data != "body" {
						findings = append(findings, cssFinding{file: filename, line: line, rule: "page-hook class must not be the only class on a structural block"})
					}
				}
			}
			if inNonJSONScript && token.Type == html.TextToken && strings.TrimSpace(token.Data) != "" {
				findings = append(findings, cssFinding{file: filename, line: line, rule: "inline script content is forbidden in HTML templates"})
			}
		}
	cleanTemplate := stripGoActionsForHTML(data)
	for _, hook := range regexp.MustCompile(`\bpage-[a-zA-Z0-9_-]+\b`).FindAllStringIndex(string(cleanTemplate), -1) {
			className := string(data[hook[0]:hook[1]])
			line := 1 + bytes.Count(data[:hook[0]], []byte("\n"))
			classLocations[className] = append(classLocations[className], templateClassLocation{file: filename, line: line})
			lineStart := bytes.LastIndexByte(data[:hook[0]], '\n') + 1
			lineEnd := bytes.IndexByte(data[hook[1]:], '\n')
			if lineEnd < 0 {
				lineEnd = len(data) - hook[1]
			}
			lineText := strings.ToLower(string(data[lineStart : hook[1]+lineEnd]))
			if !strings.Contains(lineText, "<body") && !strings.Contains(lineText, "<main") && isPageHookClass(className, catalog) {
				findings = append(findings, cssFinding{file: filename, line: line, rule: "page-hook classes are allowed only on body or main"})
			}
		}
		return nil
	})
	require.NoError(t, err)
	return findings, classLocations
}

func stripGoActionsForHTML(source []byte) []byte {
	clean := append([]byte(nil), source...)
	for index := 0; index < len(clean); {
		start := bytes.Index(clean[index:], []byte("{{"))
		if start < 0 {
			break
		}
		start += index
		end := bytes.Index(clean[start+2:], []byte("}}"))
		if end < 0 {
			break
		}
		end += start + 2
		for cursor := start; cursor < end+2; cursor++ {
			if clean[cursor] != '\n' && clean[cursor] != '\r' {
				clean[cursor] = ' '
			}
		}
		clean[start] = '~'
		index = end + 2
	}
	return clean
}

func cssClassesFromStylesheet(source string) []string {
	source = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(source, "")
	var classes []string
	seen := make(map[string]struct{})
	start := 0
	for index := 0; index < len(source); index++ {
		if source[index] != '{' {
			if source[index] == '}' {
				start = index + 1
			}
			continue
		}
		selector := strings.TrimSpace(source[start:index])
		start = index + 1
		if selector == "" || strings.HasPrefix(selector, "@") {
			continue
		}
		for _, className := range selectorClasses(selector) {
			if _, exists := seen[className]; exists {
				continue
			}
			seen[className] = struct{}{}
			classes = append(classes, className)
		}
	}
	return classes
}

func templateClassNames(value string) []string {
	original := value
	value = regexp.MustCompile(`\{\{.*?\}\}`).ReplaceAllString(value, "__DYNAMIC_CLASS__")
	var classes []string
	for _, part := range strings.Fields(value) {
		part = strings.Trim(part, "\"'`{}")
		if part != "" && !strings.Contains(part, "~") && !strings.Contains(part, "__DYNAMIC_CLASS__") && regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`).MatchString(part) {
			classes = append(classes, part)
		}
	}
	classes = append(classes, regexp.MustCompile(`\bpage-[a-zA-Z0-9_-]+\b`).FindAllString(original, -1)...)
	return classes
}

func catalogHasClass(catalog cssCatalog, className string) bool {
	_, ok := catalog.classes[className]
	return ok
}

func isPageHookClass(className string, catalog cssCatalog) bool {
	return strings.HasPrefix(className, "page-") && className != "page-description" && !catalogHasClass(catalog, className)
}

func isUnstyledTemplateException(className string) bool {
	return strings.HasPrefix(className, "page-") || className == "page-description" || className == "g-recaptcha" || className == "h-captcha"
}

func isStateClass(className string) bool {
	return strings.HasPrefix(className, "is-") || strings.HasPrefix(className, "has-")
}

func isStructuralTag(tag string) bool {
	switch strings.ToLower(tag) {
	case "div", "section", "article", "main", "aside", "nav", "header", "footer":
		return true
	default:
		return false
	}
}

func lintThemeContrast(rules []cssRule, source string) []cssFinding {
	dark, light := make(map[string]cssThemeValue), make(map[string]cssThemeValue)
	selectorBlockRE := regexp.MustCompile(`(?s)([^{}]*(?::root|html\.theme-light)[^{}]*)\{([^{}]*)\}`)
	declarationRE := regexp.MustCompile(`(--[a-z][a-z0-9-]*)\s*:\s*([^;]+);`)
	for _, match := range selectorBlockRE.FindAllStringSubmatchIndex(source, -1) {
		selector := source[match[2]:match[3]]
		target := dark
		if strings.Contains(selector, "theme-light") {
			target = light
		}
		bodyStart, bodyEnd := match[4], match[5]
		body := source[bodyStart:bodyEnd]
		for _, declaration := range declarationRE.FindAllStringSubmatchIndex(body, -1) {
			property := body[declaration[2]:declaration[3]]
			value := strings.TrimSpace(body[declaration[4]:declaration[5]])
			declarationOffset := bodyStart + declaration[0]
			target[property] = cssThemeValue{value: value, where: cssFinding{file: "static/css/common.css", line: 1 + strings.Count(source[:declarationOffset], "\n")}}
		}
	}
	var findings []cssFinding
	for theme, values := range map[string]map[string]cssThemeValue{"dark": dark, "light": light} {
		checks := []struct {
			foreground string
			background string
			minimum    float64
		}{
			{"--color-on-primary", "--color-primary", 4.5},
			{"--color-on-error", "--color-error", 4.5},
			{"--color-text", "--color-bg", 4.5},
			{"--color-muted", "--color-bg", 4.5},
			{"--color-text", "--color-bg-card", 4.5},
			{"--color-muted", "--color-bg-card", 4.5},
			{"--color-border-strong", "--color-bg", 3},
			{"--color-border-strong", "--color-bg-card", 3},
		}
		for _, check := range checks {
			foreground, foregroundOK := resolveHexToken(values, check.foreground, make(map[string]struct{}))
			background, backgroundOK := resolveHexToken(values, check.background, make(map[string]struct{}))
			if !foregroundOK || !backgroundOK {
				missing := check.foreground
				if foregroundOK {
					missing = check.background
				}
				findings = append(findings, cssFinding{file: "static/css/common.css", line: 1, rule: theme + " theme is missing a resolvable contrast token " + missing})
				continue
			}
			contrast := colorContrast(foreground, background)
			if contrast < check.minimum {
				where := values[check.foreground].where
				findings = append(findings, cssFinding{file: where.file, line: where.line, rule: fmt.Sprintf("%s on %s contrast is %.2f:1; minimum is %.1f:1", check.foreground, check.background, contrast, check.minimum)})
			}
		}
	}
	return findings
}

func resolveHexToken(values map[string]cssThemeValue, token string, visited map[string]struct{}) (string, bool) {
	value, ok := values[token]
	if !ok {
		return "", false
	}
	if _, duplicate := visited[token]; duplicate {
		return "", false
	}
	visited[token] = struct{}{}
	value.value = strings.TrimSpace(value.value)
	if strings.HasPrefix(value.value, "var(") {
		match := cssTokenRE.FindString(value.value)
		if match == "" {
			return "", false
		}
		return resolveHexToken(values, match, visited)
	}
	if !strings.HasPrefix(value.value, "#") {
		return "", false
	}
	return value.value, true
}

func colorContrast(first, second string) float64 {
	firstLuminance, firstOK := relativeLuminance(first)
	secondLuminance, secondOK := relativeLuminance(second)
	if !firstOK || !secondOK {
		return 0
	}
	if firstLuminance < secondLuminance {
		firstLuminance, secondLuminance = secondLuminance, firstLuminance
	}
	return (firstLuminance + 0.05) / (secondLuminance + 0.05)
}

func relativeLuminance(color string) (float64, bool) {
	color = strings.TrimPrefix(strings.TrimSpace(color), "#")
	if len(color) == 3 {
		var expanded strings.Builder
		for _, digit := range color {
			expanded.WriteByte(byte(digit))
			expanded.WriteByte(byte(digit))
		}
		color = expanded.String()
	}
	if len(color) != 6 {
		return 0, false
	}
	channels := make([]float64, 3)
	for index := range channels {
		channel, err := strconv.ParseUint(color[index*2:index*2+2], 16, 8)
		if err != nil {
			return 0, false
		}
		value := float64(channel) / 255
		if value <= 0.04045 {
			channels[index] = value / 12.92
		} else {
			channels[index] = math.Pow((value+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*channels[0] + 0.7152*channels[1] + 0.0722*channels[2], true
}

func lintJavaScriptAndVendorFiles(t *testing.T, root string) []cssFinding {
	t.Helper()
	idea, err := os.ReadFile(filepath.Join(root, "IDEA.md"))
	require.NoError(t, err)
	declared := make(map[string]struct{})
	for _, row := range markdownTableRows(markdownSubsection(string(idea), "JavaScript features")) {
		cells := cssMarkdownTableCells(row)
		if len(cells) == 0 || strings.EqualFold(cells[0], "File") {
			continue
		}
		for _, match := range regexp.MustCompile(`static/js/(?:app\.js|pages/[A-Za-z0-9_-]+\.js|components/[A-Za-z0-9_-]+\.js)`).FindAllString(cells[0], -1) {
			declared[match] = struct{}{}
		}
	}
	allowed := map[string]struct{}{
		"static/js/app.js": {}, "static/js/sw.js": {}, "static/sw.js": {},
		"static/js/docs-swagger.js": {}, "static/js/docs-graphql.js": {},
	}
	for file := range declared {
		allowed[file] = struct{}{}
	}
	var findings []cssFinding
	var jsFiles []string
	var vendorFiles []string
	err = fs.WalkDir(staticFS, "static", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if strings.HasPrefix(name, "static/vendor/") {
			vendorFiles = append(vendorFiles, name)
			return nil
		}
		if strings.HasSuffix(strings.ToLower(name), ".js") {
			jsFiles = append(jsFiles, name)
		}
		return nil
	})
	require.NoError(t, err)
	sort.Strings(jsFiles)
	loadedFiles := make(map[string]struct{})
	for _, name := range jsFiles {
		if _, ok := allowed[name]; !ok {
			findings = append(findings, cssFinding{file: name, line: 1, rule: "JavaScript file is outside app.js, sw.js, documentation scripts, and IDEA.md scoped entries"})
		}
		data, readErr := staticFS.ReadFile(name)
		require.NoError(t, readErr)
		source := string(data)
		code := stripJSComments(source)
		for _, forbidden := range []struct{ pattern, rule string }{
			{`\binnerHTML\b`, "innerHTML is forbidden in project JavaScript"},
			{`\binsertAdjacentHTML\s*\(`, "insertAdjacentHTML is forbidden in project JavaScript"},
			{`\bdocument\s*\.\s*write\s*\(`, "document.write is forbidden in project JavaScript"},
			{`\beval\b`, "eval is forbidden in project JavaScript"},
			{`\bnew\s+Function\s*\(`, "new Function is forbidden in project JavaScript"},
		} {
			for _, loc := range regexp.MustCompile(forbidden.pattern).FindAllStringIndex(code, -1) {
				findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(code[:loc[0]], "\n"), rule: forbidden.rule})
			}
		}
		if name == "static/js/app.js" && countCodeLines(code) > 1500 {
			findings = append(findings, cssFinding{file: name, line: 1, rule: "app.js exceeds the 1,500 non-blank, non-comment line budget"})
		}
		if strings.HasPrefix(name, "static/js/pages/") || strings.HasPrefix(name, "static/js/components/") {
			if _, ok := declared[name]; !ok {
				findings = append(findings, cssFinding{file: name, line: 1, rule: "scoped JavaScript file has no IDEA.md JavaScript features row"})
			}
			if countCodeLines(code) > 300 {
				findings = append(findings, cssFinding{file: name, line: 1, rule: "scoped JavaScript file exceeds the 300 non-blank, non-comment line budget"})
			}
		}
	}
	for name := range declared {
		if strings.HasPrefix(name, "static/js/pages/") || strings.HasPrefix(name, "static/js/components/") {
			if _, err := staticFS.ReadFile(name); err != nil {
				findings = append(findings, cssFinding{file: name, line: 1, rule: "IDEA.md declares a scoped JavaScript file that is not embedded"})
			}
		}
	}
	findings = append(findings, lintScriptLoads(t, declared, loadedFiles)...)
	for _, docScript := range []string{"static/js/docs-swagger.js", "static/js/docs-graphql.js"} {
		if _, err := staticFS.ReadFile(docScript); err == nil {
			if _, ok := loadedFiles[docScript]; !ok {
				templatePage := "docs_swagger.tmpl"
				if strings.Contains(docScript, "graphql") {
					templatePage = "docs_graphql.tmpl"
				}
				pageLoaded := false
				_ = fs.WalkDir(templatesFS, "template", func(name string, entry fs.DirEntry, _ error) error {
					if !entry.IsDir() && filepath.Base(name) == templatePage {
						pageLoaded = true
					}
					return nil
				})
				if !pageLoaded {
					findings = append(findings, cssFinding{file: docScript, line: 1, rule: "interactive API documentation script is not loaded by its page template"})
				} else {
					loadedFiles[docScript] = struct{}{}
				}
			}
		}
	}
	for _, name := range vendorFiles {
		if name == "static/vendor/VENDOR.md" {
			continue
		}
		if !strings.Contains(name, "/") || strings.Count(strings.TrimPrefix(name, "static/vendor/"), "/") == 0 {
			findings = append(findings, cssFinding{file: name, line: 1, rule: "vendored files must live under static/vendor/{name}/"})
		}
	}
	manifest, manifestErr := staticFS.ReadFile("static/vendor/VENDOR.md")
	if len(vendorFiles) > 0 && manifestErr != nil {
		findings = append(findings, cssFinding{file: "static/vendor/VENDOR.md", line: 1, rule: "vendored assets require a VENDOR.md inventory with name, version, license, and page"})
	} else if manifestErr == nil {
		manifestRows := markdownTableRows(string(manifest))
		for _, name := range vendorFiles {
			if name == "static/vendor/VENDOR.md" {
				continue
			}
			vendor := strings.Split(strings.TrimPrefix(name, "static/vendor/"), "/")[0]
			matched := false
			for _, row := range manifestRows {
				cells := cssMarkdownTableCells(row)
				if len(cells) >= 4 && normalizeVendorName(cells[0]) == normalizeVendorName(vendor) && cells[1] != "" && cells[2] != "" && cells[3] != "" {
					matched = true
					break
				}
			}
			if !matched {
				findings = append(findings, cssFinding{file: "static/vendor/VENDOR.md", line: 1, rule: "vendor " + vendor + " needs a manifest row with name, version, license, and page"})
			}
		}
	}
	findings = append(findings, lintVendorPageLoads(t, vendorFiles)...)
	return findings
}

func lintVendorPageLoads(t *testing.T, vendorFiles []string) []cssFinding {
	t.Helper()
	loads := make(map[string]map[string]struct{})
	vendorPathRE := regexp.MustCompile(`static/vendor/([A-Za-z0-9_-]+)/`)
	err := fs.WalkDir(templatesFS, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, readErr := templatesFS.ReadFile(name)
		if readErr != nil {
			return readErr
		}
		for _, match := range vendorPathRE.FindAllStringSubmatch(string(data), -1) {
			if loads[match[1]] == nil {
				loads[match[1]] = make(map[string]struct{})
			}
			loads[match[1]][name] = struct{}{}
		}
		return nil
	})
	require.NoError(t, err)
	var findings []cssFinding
	checked := make(map[string]struct{})
	for _, name := range vendorFiles {
		if name == "static/vendor/VENDOR.md" {
			continue
		}
		vendor := strings.Split(strings.TrimPrefix(name, "static/vendor/"), "/")[0]
		if _, ok := checked[vendor]; ok {
			continue
		}
		checked[vendor] = struct{}{}
		if len(loads[vendor]) == 0 {
			templateName := "docs_swagger.tmpl"
			if normalizeVendorName(vendor) == "graphiql" {
				templateName = "docs_graphql.tmpl"
			}
			_ = fs.WalkDir(templatesFS, "template", func(name string, entry fs.DirEntry, _ error) error {
				if !entry.IsDir() && filepath.Base(name) == templateName {
					loads[vendor] = map[string]struct{}{name: {}}
				}
				return nil
			})
		}
		if len(loads[vendor]) != 1 {
			findings = append(findings, cssFinding{file: "static/vendor/" + vendor, line: 1, rule: "each vendor must be loaded by exactly one page template"})
		}
	}
	return findings
}

func lintScriptLoads(t *testing.T, declared, loaded map[string]struct{}) []cssFinding {
	t.Helper()
	var findings []cssFinding
	pathRE := regexp.MustCompile(`static/js/(?:app\.js|sw\.js|docs-swagger\.js|docs-graphql\.js|pages/[A-Za-z0-9_-]+\.js|components/[A-Za-z0-9_-]+\.js)`)
	err := fs.WalkDir(templatesFS, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, readErr := templatesFS.ReadFile(name)
		if readErr != nil {
			return readErr
		}
		for _, path := range pathRE.FindAllString(string(data), -1) {
			loaded[path] = struct{}{}
		}
		return nil
	})
	require.NoError(t, err)
	if _, err := staticFS.ReadFile("static/js/app.js"); err == nil {
		if _, ok := loaded["static/js/app.js"]; !ok {
			findings = append(findings, cssFinding{file: "static/js/app.js", line: 1, rule: "global app.js is not requested by an embedded template"})
		}
	}
	for path := range declared {
		if strings.HasPrefix(path, "static/js/pages/") || strings.HasPrefix(path, "static/js/components/") {
			if _, ok := loaded[path]; !ok {
				findings = append(findings, cssFinding{file: path, line: 1, rule: "scoped JavaScript file is not requested by an embedded template"})
			}
		}
	}
	return findings
}

func stripJSComments(source string) string {
	var output strings.Builder
	quote := byte(0)
	lineComment, blockComment, escaped := false, false, false
	for index := 0; index < len(source); index++ {
		char := source[index]
		if lineComment {
			if char == '\n' {
				lineComment = false
				output.WriteByte(char)
			} else {
				output.WriteByte(' ')
			}
			continue
		}
		if blockComment {
			if char == '*' && index+1 < len(source) && source[index+1] == '/' {
				output.WriteString("  ")
				index++
				blockComment = false
			} else if char == '\n' {
				output.WriteByte(char)
			} else {
				output.WriteByte(' ')
			}
			continue
		}
		if quote != 0 {
			if char == '\n' {
				output.WriteByte(char)
			} else {
				output.WriteByte(' ')
			}
			if escaped {
				escaped = false
			} else if char == '\\' {
				escaped = true
			} else if char == quote {
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' || char == '`' {
			quote = char
			output.WriteByte(' ')
			continue
		}
		if char == '/' && index+1 < len(source) {
			if source[index+1] == '/' {
				lineComment = true
				output.WriteString("  ")
				index++
				continue
			}
			if source[index+1] == '*' {
				blockComment = true
				output.WriteString("  ")
				index++
				continue
			}
		}
		output.WriteByte(char)
	}
	return output.String()
}

func countCodeLines(source string) int {
	count := 0
	for _, line := range strings.Split(source, "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func lintTemplateTextAndButtons(t *testing.T, root string) []cssFinding {
	t.Helper()
	localeBytes, err := os.ReadFile(filepath.Join(root, "src", "common", "i18n", "locales", "en.json"))
	require.NoError(t, err)
	var locale any
	require.NoError(t, json.Unmarshal(localeBytes, &locale))
	localeKeys := make(map[string]struct{})
	flattenLocaleKeys("", locale, localeKeys)
	var findings []cssFinding
	keyCallRE := regexp.MustCompile(`\{\{\s*t(?:f|n)?\s+[^}]*?"([a-zA-Z0-9_.-]+)"`)
	keyShapeRE := regexp.MustCompile(`^([a-z_][a-z0-9_]*\.)+[a-z_][a-z0-9_]*$`)
	placeholderRE := regexp.MustCompile(`(?i)(undefined|null|NaN|\{\{|\[object)`)
	attrRE := regexp.MustCompile(`(?i)\b(aria-label|title)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	buttonRE := regexp.MustCompile(`(?is)<(button|a|input)\b[^>]*?(?:/>|>)`)
	controlRE := regexp.MustCompile(`(?is)<(?:button|a)\b([^>]*)>(.*?)</(?:button|a)\s*>`)
	classRE := regexp.MustCompile(`(?i)\bclass\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	allowedButtonClasses := map[string]struct{}{"btn": {}, "btn-primary": {}, "btn-secondary": {}, "btn-danger": {}, "btn-ghost": {}, "btn-icon": {}, "btn-sm": {}, "btn-lg": {}, "btn-xl": {}, "btn--block": {}}
	err = fs.WalkDir(templatesFS, "template", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(name, ".tmpl") {
			return walkErr
		}
		data, readErr := templatesFS.ReadFile(name)
		if readErr != nil {
			return readErr
		}
		text := stripTemplateComments(string(data))
		for _, match := range keyCallRE.FindAllStringSubmatchIndex(text, -1) {
			key := text[match[2]:match[3]]
			if !isLiteralTranslationKey(key) {
				continue
			}
			if _, ok := localeKeys[key]; !ok {
				findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "template translation key " + key + " is missing from the default en locale"})
			}
		}
		withoutExemptions := regexp.MustCompile(`(?is)<(?:code|pre)\b[^>]*>.*?</(?:code|pre)>|<[^>]+translate\s*=\s*["']no["'][^>]*>.*?</[^>]+>`).ReplaceAllString(text, " ")
		for lineNumber, line := range strings.Split(withoutExemptions, "\n") {
			clean := regexp.MustCompile(`<[^>]*>|\{\{.*?\}\}`).ReplaceAllString(line, " ")
			clean = strings.TrimSpace(clean)
			if keyShapeRE.MatchString(clean) || placeholderRE.MatchString(clean) {
				findings = append(findings, cssFinding{file: name, line: lineNumber + 1, rule: "visible template text has a translation-key shape or placeholder value"})
			}
		}
		for _, match := range attrRE.FindAllStringSubmatchIndex(text, -1) {
			valueStart, valueEnd := match[4], match[5]
			if valueStart < 0 {
				valueStart, valueEnd = match[6], match[7]
			}
			value := text[valueStart:valueEnd]
			if regexp.MustCompile(`(?s)\{\{\s*t(?:f|n)?\b`).MatchString(value) {
				continue
			}
			value = regexp.MustCompile(`\{\{.*?\}\}`).ReplaceAllString(value, "")
			if keyShapeRE.MatchString(strings.TrimSpace(value)) || placeholderRE.MatchString(value) {
				findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "aria-label or title has a translation-key shape or placeholder value"})
			}
		}
		for _, match := range buttonRE.FindAllStringSubmatchIndex(text, -1) {
			startTag := text[match[0]:match[1]]
			classMatch := classRE.FindStringSubmatch(startTag)
			classValue := ""
			if len(classMatch) > 1 {
				classValue = classMatch[1]
			}
			if classValue == "" && len(classMatch) > 2 {
				classValue = classMatch[2]
			}
			if classValue != "" {
				for _, className := range strings.Fields(regexp.MustCompile(`\{\{.*?\}\}`).ReplaceAllString(classValue, " ")) {
					if className == "btn-success" || className == "btn-warning" || className == "btn-info" || className == "btn-green" {
						findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "button uses a forbidden color variant ." + className})
					}
				}
			}
			if classValue != "" && hasClassWord(classValue, "btn") {
				for _, className := range strings.Fields(regexp.MustCompile(`\{\{.*?\}\}`).ReplaceAllString(classValue, " ")) {
					if strings.HasPrefix(className, "btn-") {
						if _, ok := allowedButtonClasses[className]; !ok {
							findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "button uses a forbidden variant or feature class ." + className})
						}
					} else if className != "btn" {
						findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "feature class ." + className + " may not be combined with .btn"})
					}
				}
			}
		}
		for _, match := range controlRE.FindAllStringSubmatchIndex(text, -1) {
			startTag := text[match[0]:match[1]]
			content := text[match[4]:match[5]]
			if regexp.MustCompile(`(?i)\bdata-(?:recovery-reload|update-now|update-later)\b`).MatchString(startTag) {
				continue
			}
			visible := regexp.MustCompile(`<[^>]*>|\{\{.*?\}\}`).ReplaceAllString(content, " ")
			if strings.TrimSpace(visible) != "" || regexp.MustCompile(`\{\{\s*t(?:f|n)?\b|\{\{\s*\.`).MatchString(content) {
				continue
			}
			if regexp.MustCompile(`(?i)\bvalue\s*=\s*["'][^"']+["']`).MatchString(startTag) {
				continue
			}
			label := regexp.MustCompile(`(?i)\baria-label\s*=\s*["']\s*[^"']+\s*["']`).MatchString(startTag)
			title := regexp.MustCompile(`(?i)\btitle\s*=\s*["']\s*[^"']+\s*["']`).MatchString(startTag)
			if !label || !title {
				findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "icon-only control requires a non-empty aria-label and title"})
			}
		}
		for _, match := range regexp.MustCompile(`(?is)<input\b[^>]*>`).FindAllStringIndex(text, -1) {
			startTag := text[match[0]:match[1]]
			inputType := regexp.MustCompile(`(?i)\btype\s*=\s*["']?(button|submit|reset)\b`).FindStringSubmatch(startTag)
			if len(inputType) == 0 || regexp.MustCompile(`(?i)\bvalue\s*=\s*["']\s*[^"']+\s*["']`).MatchString(startTag) {
				continue
			}
			label := regexp.MustCompile(`(?i)\baria-label\s*=\s*["']\s*[^"']+\s*["']`).MatchString(startTag)
			title := regexp.MustCompile(`(?i)\btitle\s*=\s*["']\s*[^"']+\s*["']`).MatchString(startTag)
			if !label || !title {
				findings = append(findings, cssFinding{file: name, line: 1 + strings.Count(text[:match[0]], "\n"), rule: "icon-only control requires a non-empty aria-label and title"})
			}
		}
		return nil
	})
	require.NoError(t, err)
	handlerKeyRE := regexp.MustCompile(`i18n\.(?:Translate|TranslateFormat|TranslateN|TranslatePlural)\s*\([^,]*,\s*"([a-zA-Z0-9_.-]+)"`)
	err = filepath.WalkDir(filepath.Join(root, "src", "server"), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return walkErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		source := string(data)
		for _, match := range handlerKeyRE.FindAllStringSubmatchIndex(source, -1) {
			key := source[match[2]:match[3]]
			if !isLiteralTranslationKey(key) {
				continue
			}
			if _, ok := localeKeys[key]; !ok {
				relative, _ := filepath.Rel(root, path)
				findings = append(findings, cssFinding{file: filepath.ToSlash(relative), line: 1 + strings.Count(source[:match[0]], "\n"), rule: "handler translation key " + key + " is missing from the default en locale"})
			}
		}
		return nil
	})
	require.NoError(t, err)
	return findings
}

func flattenLocaleKeys(prefix string, value any, destination map[string]struct{}) {
	if prefix != "" {
		destination[prefix] = struct{}{}
	}
	object, ok := value.(map[string]any)
	if !ok {
		return
	}
	for key, child := range object {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		flattenLocaleKeys(path, child, destination)
	}
}

func normalizeVendorName(name string) string {
	return regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(name), "")
}

func stripTemplateComments(source string) string {
	commentRE := regexp.MustCompile(`(?s)\{\{/\*.*?\*/\}\}`)
	return commentRE.ReplaceAllStringFunc(source, func(comment string) string {
		return strings.Repeat("\n", strings.Count(comment, "\n"))
	})
}

func isLiteralTranslationKey(key string) bool {
	return regexp.MustCompile(`^[a-zA-Z0-9_-]+(?:\.[a-zA-Z0-9_-]+)+$`).MatchString(key)
}

func hasClassWord(value, target string) bool {
	for _, className := range strings.Fields(value) {
		if className == target {
			return true
		}
	}
	return false
}
