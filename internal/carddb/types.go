package carddb

import "strings"

// RoleMask encodes card strategic roles as a 64-bit bitmask.
type RoleMask uint64

const (
	RoleStarter RoleMask = 1 << iota
	RoleExtender
	RoleHandTrap
	RoleNegate
	RoleOmniNegate
	RoleQuickDisruption
	RoleBoardBreaker
	RoleFloodgate
	RoleDrawPower
	RoleGYResource
	RoleBossPayoff
	RoleLocksExtraDeck
)

const NumRoles = 12

// RoleIndex maps each RoleMask bit to a dense 0..11 score array index.
const (
	IdxStarter = iota
	IdxExtender
	IdxHandTrap
	IdxNegate
	IdxOmniNegate
	IdxQuickDisruption
	IdxBoardBreaker
	IdxFloodgate
	IdxDrawPower
	IdxGYResource
	IdxBossPayoff
	IdxLocksExtraDeck
)

type RoleInfo struct {
	Mask  RoleMask
	Index int
	Name  string
}

var AllRoles = []RoleInfo{
	{RoleStarter, IdxStarter, "Starter"},
	{RoleExtender, IdxExtender, "Extender"},
	{RoleHandTrap, IdxHandTrap, "HandTrap"},
	{RoleNegate, IdxNegate, "Negate"},
	{RoleOmniNegate, IdxOmniNegate, "OmniNegate"},
	{RoleQuickDisruption, IdxQuickDisruption, "QuickDisruption"},
	{RoleBoardBreaker, IdxBoardBreaker, "BoardBreaker"},
	{RoleFloodgate, IdxFloodgate, "Floodgate"},
	{RoleDrawPower, IdxDrawPower, "DrawPower"},
	{RoleGYResource, IdxGYResource, "GYResource"},
	{RoleBossPayoff, IdxBossPayoff, "BossPayoff"},
	{RoleLocksExtraDeck, IdxLocksExtraDeck, "LocksExtraDeck"},
}

func (m RoleMask) Has(bit RoleMask) bool {
	return (m & bit) != 0
}

func (m RoleMask) Names() []string {
	var out []string
	for _, r := range AllRoles {
		if m.Has(r.Mask) {
			out = append(out, r.Name)
		}
	}
	return out
}

func (m RoleMask) String() string {
	names := m.Names()
	if len(names) == 0 {
		return "None"
	}
	return strings.Join(names, "|")
}

// MatchesSetcode checks ygopro-core sub-archetype matching semantics:
// (cardSC & 0x0fff) == (querySC & 0x0fff) && (cardSC & 0xf000 & querySC) == (querySC & 0xf000).
func MatchesSetcode(cardSC, querySC uint16) bool {
	if cardSC == 0 || querySC == 0 {
		return false
	}
	setType := querySC & 0x0fff
	setSub := querySC & 0xf000
	return (cardSC&0x0fff) == setType && (cardSC&0xf000&setSub) == setSub
}

// ParsedEffect captures one Lua Effect (e1, e2, ...) and its resolved callback bodies.
type ParsedEffect struct {
	VarName               string   `json:"var_name"`
	ClonedFrom            string   `json:"cloned_from,omitempty"`
	TypeExpr              string   `json:"type_expr,omitempty"`
	CodeExpr              string   `json:"code_expr,omitempty"`
	CategoryExpr          string   `json:"category_expr,omitempty"`
	PropertyExpr          string   `json:"property_expr,omitempty"`
	RangeExpr             string   `json:"range_expr,omitempty"`
	TargetRange           string   `json:"target_range,omitempty"`
	CountLimit            string   `json:"count_limit,omitempty"`
	TypeMask              uint64   `json:"type_mask"`
	CodeVal               uint64   `json:"code_val"`
	CategoryMask          uint64   `json:"category_mask"`
	PropertyMask          uint64   `json:"property_mask"`
	RangeMask             uint64   `json:"range_mask"`
	ConditionRefs         []string `json:"condition_refs,omitempty"`
	CostRefs              []string `json:"cost_refs,omitempty"`
	TargetRefs            []string `json:"target_refs,omitempty"`
	OperationRefs         []string `json:"operation_refs,omitempty"`
	ValueRefs             []string `json:"value_refs,omitempty"`
	ConditionBody         string   `json:"condition_body,omitempty"`
	CostBody              string   `json:"cost_body,omitempty"`
	TargetBody            string   `json:"target_body,omitempty"`
	OperationBody         string   `json:"operation_body,omitempty"`
	ValueBody             string   `json:"value_body,omitempty"`
	IsPlayerLock          bool     `json:"is_player_lock,omitempty"`
	LocksExtraDeck        bool     `json:"locks_extra_deck,omitempty"`
	TargetsCard           bool     `json:"targets_card,omitempty"`
	HasCost               bool     `json:"has_cost,omitempty"`
	IsHOPT                bool     `json:"is_hopt,omitempty"`
	NonDestructionRemoval bool     `json:"non_destruction_removal,omitempty"`
	SummonLockType        string   `json:"summon_lock_type,omitempty"`
}

// ScriptAnalysis holds all extracted Lua signals for a card.
type ScriptAnalysis struct {
	ScriptPath    string         `json:"script_path"`
	ViaAlias      bool           `json:"via_alias"`
	HasScript     bool           `json:"has_script"`
	ListedNames   []uint32       `json:"listed_names"`
	ListedSeries  []uint16       `json:"listed_series"`
	Effects       []ParsedEffect `json:"effects"`
	SummonProcs   []string       `json:"summon_procs,omitempty"`
	CustomActLock bool           `json:"custom_act_lock,omitempty"`
}

// TextFlag encodes precomputed lowercase card-description signals for zero-allocation search evaluation.
type TextFlag uint32

const (
	TextFlagCounterGatedNegate TextFlag = 1 << iota
	TextFlagCounterGenerator
	TextFlagEffectBecomes
	TextFlagStandbySummon
	TextFlagEndPhaseAdd
	TextFlagPiercing
	TextFlagWinDuel
	TextFlagQuickEffect
	TextFlagCanAttackInDef
	TextFlagApplyDefDamage
	TextFlagCenterMMZ
)

// CardRecord combines cards.cdb data/texts with parsed Lua analysis and role scores.
type CardRecord struct {
	ID         uint32            `json:"id"`
	OT         uint32            `json:"ot"`
	Alias      uint32            `json:"alias"`
	Setcodes   [4]uint16         `json:"setcodes"`
	Type       uint32            `json:"type"`
	ATK        int32             `json:"atk"`
	DEF        int32             `json:"def"`
	Level      uint32            `json:"level"`
	LScale     uint32            `json:"lscale"`
	RScale     uint32            `json:"rscale"`
	LinkMarker uint32            `json:"link_marker"`
	Race       uint64            `json:"race"`
	Attribute  uint32            `json:"attribute"`
	Category   uint64            `json:"category"`
	Name       string            `json:"name"`
	Desc       string            `json:"desc"`
	Strings    [16]string        `json:"strings"`
	Analysis   ScriptAnalysis    `json:"analysis"`
	RoleMask   RoleMask          `json:"role_mask"`
	Scores     [NumRoles]float64 `json:"scores"`

	descLower     string
	nameLower     string
	textFlags     TextFlag
	textCacheInit bool
}

// InitTextCache precomputes lowercased Name/Desc and hot-path text flags once at load time
// so concurrent ISMCTS search goroutines read them lock-free with zero allocations.
func (c *CardRecord) InitTextCache() {
	if c == nil || c.textCacheInit {
		return
	}
	c.nameLower = strings.ToLower(c.Name)
	c.descLower = strings.ToLower(c.Desc)
	c.textFlags = computeTextFlags(c.descLower)
	c.textCacheInit = true
}

func computeTextFlags(low string) TextFlag {
	if low == "" {
		return 0
	}
	var f TextFlag
	if strings.Contains(low, "remove ") && strings.Contains(low, " counter") &&
		(strings.Contains(low, "negate") || strings.Contains(low, "destroy")) {
		f |= TextFlagCounterGatedNegate
	}
	if strings.Contains(low, "place ") && strings.Contains(low, " counter") {
		f |= TextFlagCounterGenerator
	}
	if strings.Contains(low, "the activated effect becomes") {
		f |= TextFlagEffectBecomes
	}
	if strings.Contains(low, "during each standby phase: you can special summon") {
		f |= TextFlagStandbySummon
	}
	if strings.Contains(low, "during the end phase") && strings.Contains(low, "add 1") {
		f |= TextFlagEndPhaseAdd
	}
	if strings.Contains(low, "piercing battle damage") {
		f |= TextFlagPiercing
	}
	if strings.Contains(low, "you win the duel") {
		f |= TextFlagWinDuel
	}
	if strings.Contains(low, "(quick effect)") {
		f |= TextFlagQuickEffect
	}
	if strings.Contains(low, "can attack while in face-up defense position") {
		f |= TextFlagCanAttackInDef
	}
	if strings.Contains(low, "apply its def for damage calculation") {
		f |= TextFlagApplyDefDamage
	}
	if strings.Contains(low, "center main monster zone") {
		f |= TextFlagCenterMMZ
	}
	return f
}

// LowerDesc returns the lowercased card description (zero-alloc when InitTextCache was called).
func (c *CardRecord) LowerDesc() string {
	if c == nil {
		return ""
	}
	if c.textCacheInit {
		return c.descLower
	}
	return strings.ToLower(c.Desc)
}

// LowerName returns the lowercased card name (zero-alloc when InitTextCache was called).
func (c *CardRecord) LowerName() string {
	if c == nil {
		return ""
	}
	if c.textCacheInit {
		return c.nameLower
	}
	return strings.ToLower(c.Name)
}

// HasTextFlag reports whether the card description matches a precomputed TextFlag.
func (c *CardRecord) HasTextFlag(flag TextFlag) bool {
	if c == nil || c.Desc == "" {
		return false
	}
	if c.textCacheInit {
		return (c.textFlags & flag) != 0
	}
	return (computeTextFlags(strings.ToLower(c.Desc)) & flag) != 0
}

// SynergyEdge represents a directed card-to-card synergy relationship.
type SynergyEdge struct {
	SrcID  uint32  `json:"src_id"`
	DstID  uint32  `json:"dst_id"`
	Kind   string  `json:"kind"` // "direct_name" or "archetype_series"
	Weight float64 `json:"weight"`
}
