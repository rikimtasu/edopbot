package carddb

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// LuaConstants stores symbolic constants preloaded from constant.lua & archetype_setcode_constants.lua.
type LuaConstants struct {
	Values map[string]uint64
}

// LoadLuaConstants parses constant.lua, archetype_setcode_constants.lua, and card_counter_constants.lua.
func LoadLuaConstants(idx *ScriptIndex) (*LuaConstants, error) {
	c := &LuaConstants{
		Values: make(map[string]uint64, 4096),
	}
	files := []string{
		"constant.lua",
		"archetype_setcode_constants.lua",
		"card_counter_constants.lua",
	}
	reAssign := regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+?)\s*$`)
	for _, fname := range files {
		path, ok := idx.ByFileName[fname]
		if !ok {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		cleaned := StripLuaComments(string(raw))
		for _, line := range strings.Split(cleaned, "\n") {
			m := reAssign.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name := m[1]
			expr := strings.TrimSpace(m[2])
			if expr == "" || strings.HasPrefix(expr, "{") || strings.HasPrefix(expr, "function") {
				continue
			}
			if val, ok := c.EvalExpr(expr); ok {
				c.Values[name] = val
			}
		}
	}
	return c, nil
}

// StripLuaComments removes --[[ ... ]] block comments and -- line comments while respecting string literals.
func StripLuaComments(src string) string {
	// Strip UTF-8 BOM if present.
	src = strings.TrimPrefix(src, "\xef\xbb\xbf")

	var out strings.Builder
	out.Grow(len(src))
	n := len(src)
	i := 0
	for i < n {
		ch := src[i]
		if ch == '"' || ch == '\'' {
			quote := ch
			out.WriteByte(ch)
			i++
			for i < n {
				c := src[i]
				out.WriteByte(c)
				i++
				if c == '\\' && i < n {
					out.WriteByte(src[i])
					i++
					continue
				}
				if c == quote {
					break
				}
			}
			continue
		}
		if ch == '-' && i+1 < n && src[i+1] == '-' {
			if i+3 < n && src[i+2] == '[' && src[i+3] == '[' {
				i += 4
				for i+1 < n && !(src[i] == ']' && src[i+1] == ']') {
					if src[i] == '\n' {
						out.WriteByte('\n')
					}
					i++
				}
				if i+1 < n {
					i += 2
				}
				continue
			}
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		out.WriteByte(ch)
		i++
	}
	return out.String()
}

// EvalExpr evaluates simple constant bitwise/arithmetic expressions from Lua scripts.
func (c *LuaConstants) EvalExpr(expr string) (uint64, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return 0, false
	}
	// Strip enclosing parens if balanced.
	for strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") && isBalancedParens(expr[1:len(expr)-1]) {
		expr = strings.TrimSpace(expr[1 : len(expr)-1])
	}
	if expr == "" {
		return 0, false
	}

	// Binary split at lowest precedence: |, +, &/~, <<
	if idx := findTopLevelOp(expr, '|'); idx >= 0 {
		l, ok1 := c.EvalExpr(expr[:idx])
		r, ok2 := c.EvalExpr(expr[idx+1:])
		if ok1 && ok2 {
			return l | r, true
		}
	}
	if idx := findTopLevelOp(expr, '+'); idx >= 0 {
		l, ok1 := c.EvalExpr(expr[:idx])
		r, ok2 := c.EvalExpr(expr[idx+1:])
		if ok1 && ok2 {
			return l + r, true
		}
	}
	if idx := findTopLevelOp(expr, '&'); idx >= 0 {
		l, ok1 := c.EvalExpr(expr[:idx])
		r, ok2 := c.EvalExpr(expr[idx+1:])
		if ok1 && ok2 {
			return l & r, true
		}
	}
	if idx := findTopLevelShift(expr, "<<"); idx >= 0 {
		l, ok1 := c.EvalExpr(expr[:idx])
		r, ok2 := c.EvalExpr(expr[idx+2:])
		if ok1 && ok2 {
			return l << r, true
		}
	}

	if val, err := strconv.ParseUint(expr, 0, 64); err == nil {
		return val, true
	}
	if c != nil {
		if val, ok := c.Values[expr]; ok {
			return val, true
		}
	}
	return 0, false
}

func isBalancedParens(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '(' {
			depth++
		} else if s[i] == ')' {
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func findTopLevelOp(s string, op byte) int {
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case ')':
			depth++
		case '(':
			depth--
		case op:
			if depth == 0 && i > 0 {
				return i
			}
		}
	}
	return -1
}

func findTopLevelShift(s string, op string) int {
	depth := 0
	for i := len(s) - 2; i >= 0; i-- {
		switch s[i] {
		case ')':
			depth++
		case '(':
			depth--
		}
		if depth == 0 && s[i:i+2] == op && i > 0 {
			return i
		}
	}
	return -1
}

var (
	reListedNames  = regexp.MustCompile(`s\.listed_names\s*=\s*\{([^}]*)\}`)
	reListedSeries = regexp.MustCompile(`s\.listed_series\s*=\s*\{([^}]*)\}`)
	reIsCode       = regexp.MustCompile(`(?:IsCode|IsSummonCode|ListsCode|ListsCodeAsMaterial)\s*\(([^)]*)\)`)
	reIsSetCard    = regexp.MustCompile(`(?:IsSetCard|IsPreviousCodeSetCard|ListsArchetype)\s*\(([^)]*)\)`)

	reFuncDecl      = regexp.MustCompile(`(?m)^(?:local\s+)?function\s+([A-Za-z_][A-Za-z0-9_.:]*)\s*\(([^)]*)\)`)
	reEffectCreate  = regexp.MustCompile(`\b(?:local\s+)?(e[A-Za-z0-9_]*)\s*=\s*(?:Effect\.CreateEffect|Effect\.GlobalEffect|Fusion\.CreateSummonEff|Ritual\.CreateProc|Ritual\.AddProcGreaterCode|Ritual\.AddProcEqualCode)\b`)
	reEffectClone   = regexp.MustCompile(`\b(?:local\s+)?(e[A-Za-z0-9_]*)\s*=\s*(e[A-Za-z0-9_]*)\s*:\s*Clone\s*\(`)
	reMethodCall    = regexp.MustCompile(`\b(e[A-Za-z0-9_]*)\s*:\s*(Set[A-Za-z0-9_]+)\s*\(`)
	reHelperRef     = regexp.MustCompile(`\b(s\.[A-Za-z0-9_]+)\b`)
	reSummonProc    = regexp.MustCompile(`\b(Fusion|Synchro|Xyz|Link|Ritual)\.(AddProc\w*|AddProcedure)`)
	reCustomCounter = regexp.MustCompile(`Duel\.AddCustomActivityCounter\s*\([^,]+,\s*ACTIVITY_SPSUMMON\s*,\s*([A-Za-z_][A-Za-z0-9_.]*)`)
)

// ParseCardScript performs structured Lua parsing: extracts listed_names/listed_series,
// parses all function bodies, tracks e1/e2/... and Clone() effects, and resolves callback bodies.
func ParseCardScript(src string, selfCode uint32, consts *LuaConstants) ScriptAnalysis {
	cleaned := StripLuaComments(src)
	sa := ScriptAnalysis{HasScript: true}

	// 1. Extract listed_names and listed_series
	seenNames := make(map[uint32]struct{})
	addName := func(id uint32) {
		if id == 0 {
			return
		}
		if _, ok := seenNames[id]; !ok {
			seenNames[id] = struct{}{}
			sa.ListedNames = append(sa.ListedNames, id)
		}
	}
	for _, m := range reListedNames.FindAllStringSubmatch(cleaned, -1) {
		for _, tok := range splitCSVTokens(m[1]) {
			if tok == "id" {
				addName(selfCode)
				continue
			}
			if val, ok := consts.EvalExpr(tok); ok && val > 0 && val <= 0xffffffff {
				addName(uint32(val))
			}
		}
	}
	for _, m := range reIsCode.FindAllStringSubmatch(cleaned, -1) {
		for _, tok := range splitCSVTokens(m[1]) {
			if tok == "id" {
				addName(selfCode)
				continue
			}
			if strings.HasPrefix(tok, "CARD_") || isDigits(tok) {
				if val, ok := consts.EvalExpr(tok); ok && val > 0 && val <= 0xffffffff {
					addName(uint32(val))
				}
			}
		}
	}

	seenSeries := make(map[uint16]struct{})
	addSeries := func(sc uint16) {
		if sc == 0 {
			return
		}
		if _, ok := seenSeries[sc]; !ok {
			seenSeries[sc] = struct{}{}
			sa.ListedSeries = append(sa.ListedSeries, sc)
		}
	}
	for _, m := range reListedSeries.FindAllStringSubmatch(cleaned, -1) {
		for _, tok := range splitCSVTokens(m[1]) {
			if val, ok := consts.EvalExpr(tok); ok && val > 0 && val <= 0xffff {
				addSeries(uint16(val))
			}
		}
	}
	for _, m := range reIsSetCard.FindAllStringSubmatch(cleaned, -1) {
		for _, tok := range splitCSVTokens(m[1]) {
			if strings.HasPrefix(tok, "SET_") || strings.HasPrefix(tok, "0x") {
				if val, ok := consts.EvalExpr(tok); ok && val > 0 && val <= 0xffff {
					addSeries(uint16(val))
				}
			}
		}
	}

	// 2. Extract function bodies map (e.g., "s.initial_effect", "s.discon", "s.target", ...)
	funcs := extractLuaFunctions(cleaned)

	// 3. Summoning procedures and custom activity counters
	for _, m := range reSummonProc.FindAllStringSubmatch(cleaned, -1) {
		sa.SummonProcs = append(sa.SummonProcs, m[1]+"."+m[2])
	}
	for _, m := range reCustomCounter.FindAllStringSubmatch(cleaned, -1) {
		fnBody := funcs[m[1]]
		if strings.Contains(fnBody, "LOCATION_EXTRA") {
			sa.CustomActLock = true
		}
	}

	// 4. Parse effects from s.initial_effect (and any global/registered effects in helper callbacks)
	initBody := funcs["s.initial_effect"]
	if initBody == "" {
		// Fallback to full cleaned source if non-standard initial_effect
		initBody = cleaned
	}
	effects := parseEffectsInBody(initBody, consts, funcs)

	// Also inspect secondary RegisterEffect calls inside callback functions (e.g. Branded Fusion s.cost)
	extraEffects := parseRegisteredCallbackEffects(funcs, consts)
	effects = append(effects, extraEffects...)

	// Resolve callback references -> full body text (following 1 hop of helper s.*filter/s.check functions)
	for i := range effects {
		ef := &effects[i]
		ef.ConditionBody = resolveRefsBody(ef.ConditionRefs, funcs)
		ef.CostBody = resolveRefsBody(ef.CostRefs, funcs)
		ef.TargetBody = resolveRefsBody(ef.TargetRefs, funcs)
		ef.OperationBody = resolveRefsBody(ef.OperationRefs, funcs)
		ef.ValueBody = resolveRefsBody(ef.ValueRefs, funcs)

		combined := ef.TargetBody + "\n" + ef.ValueBody + "\n" + ef.ConditionBody + "\n" + ef.CostBody
		if strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_SPECIAL_SUMMON") &&
			strings.Contains(ef.TargetRange, "1,0") &&
			(strings.Contains(combined, "LOCATION_EXTRA") || strings.Contains(combined, "IsLocation(LOCATION_EXTRA)") || sa.CustomActLock) {
			ef.LocksExtraDeck = true
		}

		// Enriched static Lua metadata for deck-agnostic AI decision-making:
		// 1. Targeting vs non-targeting
		if strings.Contains(ef.PropertyExpr, "EFFECT_FLAG_CARD_TARGET") ||
			strings.Contains(ef.TargetBody, "Duel.SelectTarget") ||
			strings.Contains(ef.TargetBody, "Duel.SetTargetCard") {
			ef.TargetsCard = true
		}
		// 2. Explicit activation cost
		if len(ef.CostRefs) > 0 || strings.TrimSpace(ef.CostBody) != "" {
			ef.HasCost = true
		}
		// 3. Hard Once Per Turn (HOPT) / Once Per Duel
		if cl := strings.TrimSpace(ef.CountLimit); cl != "" {
			if strings.Contains(cl, ",") ||
				strings.Contains(cl, "EFFECT_COUNT_CODE_OATH") ||
				strings.Contains(cl, "EFFECT_COUNT_CODE_DUEL") ||
				strings.Contains(cl, "EFFECT_COUNT_CODE_SINGLE") {
				ef.IsHOPT = true
			}
		}
		// 4. Non-destruction removal (send to GY, banish, bounce, spin) without Duel.Destroy
		opAndCat := ef.OperationBody + "\n" + ef.CategoryExpr
		hasNonDest := strings.Contains(ef.OperationBody, "Duel.SendtoGrave") ||
			strings.Contains(ef.OperationBody, "Duel.Remove") ||
			strings.Contains(ef.OperationBody, "Duel.SendtoDeck") ||
			strings.Contains(ef.OperationBody, "Duel.SendtoHand") ||
			strings.Contains(ef.CategoryExpr, "CATEGORY_REMOVE") ||
			strings.Contains(ef.CategoryExpr, "CATEGORY_TODECK") ||
			strings.Contains(ef.CategoryExpr, "CATEGORY_TOHAND") ||
			strings.Contains(ef.CategoryExpr, "CATEGORY_TOGRAVE")
		hasDest := strings.Contains(ef.OperationBody, "Duel.Destroy") || strings.Contains(ef.CategoryExpr, "CATEGORY_DESTROY")
		if hasNonDest && !hasDest && !strings.Contains(opAndCat, "CATEGORY_SEARCH") {
			ef.NonDestructionRemoval = true
		}
		// 5. Summon lock classification
		if strings.Contains(ef.CodeExpr, "EFFECT_CANNOT_SPECIAL_SUMMON") {
			switch {
			case ef.LocksExtraDeck:
				ef.SummonLockType = "extra"
			case strings.Contains(combined, "IsAttribute") || strings.Contains(combined, "ATTRIBUTE_"):
				ef.SummonLockType = "attribute"
			case strings.Contains(combined, "IsRace") || strings.Contains(combined, "RACE_"):
				ef.SummonLockType = "race"
			case strings.Contains(combined, "IsSetCard") || strings.Contains(combined, "SET_"):
				ef.SummonLockType = "setcode"
			default:
				ef.SummonLockType = "generic"
			}
		}
	}
	sa.Effects = effects
	return sa
}

func parseEffectsInBody(body string, consts *LuaConstants, funcs map[string]string) []ParsedEffect {
	var order []string
	byVar := make(map[string]*ParsedEffect)

	ensureVar := func(name string) *ParsedEffect {
		if e, ok := byVar[name]; ok {
			return e
		}
		e := &ParsedEffect{VarName: name}
		byVar[name] = e
		order = append(order, name)
		return e
	}

	// Scan line-by-line / statement-by-statement in order so Clone() inherits prior properties accurately.
	for _, line := range strings.Split(body, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}

		if m := reEffectClone.FindStringSubmatch(trim); m != nil {
			dstName := m[1]
			srcName := m[2]
			var cloned ParsedEffect
			if src, ok := byVar[srcName]; ok {
				cloned = *src
				cloned.ConditionRefs = append([]string(nil), src.ConditionRefs...)
				cloned.CostRefs = append([]string(nil), src.CostRefs...)
				cloned.TargetRefs = append([]string(nil), src.TargetRefs...)
				cloned.OperationRefs = append([]string(nil), src.OperationRefs...)
				cloned.ValueRefs = append([]string(nil), src.ValueRefs...)
			}
			cloned.VarName = dstName
			cloned.ClonedFrom = srcName
			if _, exists := byVar[dstName]; !exists {
				order = append(order, dstName)
			}
			byVar[dstName] = &cloned
			continue
		}

		if m := reEffectCreate.FindStringSubmatch(trim); m != nil {
			varName := m[1]
			ef := ensureVar(varName)
			if strings.Contains(trim, "Fusion.CreateSummonEff") {
				ef.TypeExpr = "EFFECT_TYPE_ACTIVATE"
				ef.TypeMask = evalOrDefault(consts, "EFFECT_TYPE_ACTIVATE")
				ef.CodeExpr = "EVENT_FREE_CHAIN"
				ef.CategoryExpr = "CATEGORY_SPECIAL_SUMMON+CATEGORY_FUSION_SUMMON"
				ef.CategoryMask = evalOrDefault(consts, "CATEGORY_SPECIAL_SUMMON+CATEGORY_FUSION_SUMMON")
				if args, ok := extractCallArgs(trim, strings.Index(trim, "Fusion.CreateSummonEff(")+len("Fusion.CreateSummonEff")); ok {
					for _, rm := range reHelperRef.FindAllStringSubmatch(args, -1) {
						ef.OperationRefs = append(ef.OperationRefs, rm[1])
					}
				}
			} else if strings.Contains(trim, "Ritual.") {
				ef.TypeExpr = "EFFECT_TYPE_ACTIVATE"
				ef.TypeMask = evalOrDefault(consts, "EFFECT_TYPE_ACTIVATE")
				ef.CodeExpr = "EVENT_FREE_CHAIN"
				ef.CategoryExpr = "CATEGORY_SPECIAL_SUMMON"
				ef.CategoryMask = evalOrDefault(consts, "CATEGORY_SPECIAL_SUMMON")
			}
			continue
		}

		for _, loc := range reMethodCall.FindAllStringSubmatchIndex(trim, -1) {
			varName := trim[loc[2]:loc[3]]
			method := trim[loc[4]:loc[5]]
			parenPos := loc[1] - 1
			args, ok := extractCallArgs(trim, parenPos)
			if !ok {
				continue
			}
			ef := ensureVar(varName)
			applyEffectSetter(ef, method, args, consts, funcs)
		}
	}

	out := make([]ParsedEffect, 0, len(order))
	for _, name := range order {
		out = append(out, *byVar[name])
	}
	return out
}

func parseRegisteredCallbackEffects(funcs map[string]string, consts *LuaConstants) []ParsedEffect {
	var extra []ParsedEffect
	for fname, body := range funcs {
		if fname == "s.initial_effect" {
			continue
		}
		if !strings.Contains(body, "Effect.CreateEffect") && !strings.Contains(body, "Effect.GlobalEffect") {
			continue
		}
		sub := parseEffectsInBody(body, consts, funcs)
		for i := range sub {
			if strings.Contains(body, "Duel.RegisterEffect") {
				sub[i].IsPlayerLock = true
			}
			extra = append(extra, sub[i])
		}
	}
	return extra
}

func applyEffectSetter(ef *ParsedEffect, method, args string, consts *LuaConstants, funcs map[string]string) {
	args = strings.TrimSpace(args)
	switch method {
	case "SetType":
		ef.TypeExpr = args
		if v, ok := consts.EvalExpr(args); ok {
			ef.TypeMask = v
		}
	case "SetCode":
		ef.CodeExpr = args
		if v, ok := consts.EvalExpr(args); ok {
			ef.CodeVal = v
		}
	case "SetCategory":
		ef.CategoryExpr = args
		if v, ok := consts.EvalExpr(args); ok {
			ef.CategoryMask = v
		}
	case "SetProperty":
		ef.PropertyExpr = args
		if v, ok := consts.EvalExpr(args); ok {
			ef.PropertyMask = v
		}
	case "SetRange":
		ef.RangeExpr = args
		if v, ok := consts.EvalExpr(args); ok {
			ef.RangeMask = v
		}
	case "SetTargetRange":
		ef.TargetRange = strings.ReplaceAll(args, " ", "")
	case "SetCountLimit":
		ef.CountLimit = args
	case "SetCondition":
		ef.ConditionRefs = append(ef.ConditionRefs, extractCallbackRefs(args, funcs)...)
	case "SetCost":
		ef.CostRefs = append(ef.CostRefs, extractCallbackRefs(args, funcs)...)
	case "SetTarget":
		ef.TargetRefs = append(ef.TargetRefs, extractCallbackRefs(args, funcs)...)
	case "SetOperation":
		ef.OperationRefs = append(ef.OperationRefs, extractCallbackRefs(args, funcs)...)
	case "SetValue":
		ef.ValueRefs = append(ef.ValueRefs, extractCallbackRefs(args, funcs)...)
	}
}

func evalOrDefault(consts *LuaConstants, expr string) uint64 {
	if v, ok := consts.EvalExpr(expr); ok {
		return v
	}
	return 0
}

func extractCallbackRefs(args string, funcs map[string]string) []string {
	var refs []string
	// Handle inline anonymous functions directly by storing synthetic ref text prefixed with "inline:"
	if strings.Contains(args, "function(") || strings.Contains(args, "function (") {
		refs = append(refs, "inline:"+args)
	}
	// Handle Cost.* / aux.* helpers (e.g. Cost.SelfDiscard, Cost.PayLP(1000))
	if strings.Contains(args, "Cost.") || strings.Contains(args, "aux.") || strings.Contains(args, "Auxiliary.") {
		refs = append(refs, "builtin:"+args)
	}
	for _, m := range reHelperRef.FindAllStringSubmatch(args, -1) {
		ref := m[1]
		if _, ok := funcs[ref]; ok {
			refs = append(refs, ref)
		} else {
			refs = append(refs, ref)
		}
	}
	return refs
}

func resolveRefsBody(refs []string, funcs map[string]string) string {
	if len(refs) == 0 {
		return ""
	}
	var sb strings.Builder
	visited := make(map[string]struct{})
	var expand func(name string, depth int)
	expand = func(name string, depth int) {
		if strings.HasPrefix(name, "inline:") {
			sb.WriteString(strings.TrimPrefix(name, "inline:"))
			sb.WriteByte('\n')
			return
		}
		if strings.HasPrefix(name, "builtin:") {
			sb.WriteString(strings.TrimPrefix(name, "builtin:"))
			sb.WriteByte('\n')
			return
		}
		if _, seen := visited[name]; seen {
			return
		}
		visited[name] = struct{}{}
		body, ok := funcs[name]
		if !ok {
			return
		}
		sb.WriteString(body)
		sb.WriteByte('\n')
		if depth < 2 {
			for _, m := range reHelperRef.FindAllStringSubmatch(body, -1) {
				expand(m[1], depth+1)
			}
		}
	}
	for _, r := range refs {
		expand(r, 0)
	}
	return sb.String()
}

func extractCallArgs(s string, openParenIdx int) (string, bool) {
	if openParenIdx < 0 || openParenIdx >= len(s) || s[openParenIdx] != '(' {
		return "", false
	}
	depth := 0
	inQuote := byte(0)
	for i := openParenIdx; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return s[openParenIdx+1 : i], true
			}
		}
	}
	return "", false
}

// extractLuaFunctions splits top-level and helper Lua functions by tracking block nesting depth.
func extractLuaFunctions(src string) map[string]string {
	out := make(map[string]string)
	matches := reFuncDecl.FindAllStringSubmatchIndex(src, -1)
	for _, m := range matches {
		name := src[m[2]:m[3]]
		bodyStart := m[1]
		bodyEnd := findLuaFunctionEnd(src, bodyStart)
		if bodyEnd > bodyStart {
			out[name] = src[bodyStart:bodyEnd]
		}
	}
	return out
}

func findLuaFunctionEnd(src string, start int) int {
	depth := 1
	n := len(src)
	i := start
	for i < n {
		c := src[i]
		if c == '"' || c == '\'' {
			q := c
			i++
			for i < n {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == q {
					i++
					break
				}
				i++
			}
			continue
		}
		if isIdentStart(c) {
			j := i + 1
			for j < n && isIdentCont(src[j]) {
				j++
			}
			word := src[i:j]
			// Ignore table/method access after '.' or ':'
			prevChar := byte(0)
			if i > 0 {
				prevChar = src[i-1]
			}
			if prevChar != '.' && prevChar != ':' {
				switch word {
				case "function", "if", "do", "repeat":
					depth++
				case "end", "until":
					depth--
					if depth == 0 {
						return i
					}
				}
			}
			i = j
			continue
		}
		i++
	}
	return n
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func splitCSVTokens(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}
