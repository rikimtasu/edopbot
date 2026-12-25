package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
)

// ParsedPuzzle represents an EDOPro/YGOPro .lua puzzle script parsed into an ocgcore.StateConfig.
type ParsedPuzzle struct {
	Name       string
	Path       string
	StateCfg   ocgcore.StateConfig
	CardCount  int
	TurnLimit  int
	Skipped    bool
	SkipReason string
}

var (
	reSetPlayerInfo = regexp.MustCompile(`Debug\.SetPlayerInfo\s*\(\s*([^,]+)\s*,\s*([^,]+)\s*,\s*([^,]+)\s*,\s*([^)]+)\)`)
	reAddCard       = regexp.MustCompile(`Debug\.AddCard\s*\(\s*([^,]+)\s*,\s*([^,]+)\s*,\s*([^,]+)\s*,\s*([^,]+)\s*,\s*([^,]+)\s*,\s*([^,)]+)`)
	rePreSummon     = regexp.MustCompile(`Debug\.PreSummon\s*\(`)
	rePreEquip      = regexp.MustCompile(`Debug\.PreEquip\s*\(`)
	rePreAddCounter = regexp.MustCompile(`Debug\.PreAddCounter\s*\(`)
)

var luaLocConstants = map[string]uint32{
	"LOCATION_DECK":    protocol.LocationDeck,
	"LOCATION_HAND":    protocol.LocationHand,
	"LOCATION_MZONE":   protocol.LocationMZone,
	"LOCATION_SZONE":   protocol.LocationSZone,
	"LOCATION_GRAVE":   protocol.LocationGrave,
	"LOCATION_REMOVED": protocol.LocationRemoved,
	"LOCATION_EXTRA":   protocol.LocationExtra,
	"LOCATION_FZONE":   protocol.LocationSZone,
	"LOCATION_PZONE":   protocol.LocationSZone,
}

var luaPosConstants = map[string]uint32{
	"POS_FACEUP_ATTACK":    protocol.PosFaceUpAttack,
	"POS_FACEDOWN_ATTACK":  protocol.PosFaceDownAttack,
	"POS_FACEUP_DEFENSE":   protocol.PosFaceUpDefense,
	"POS_FACEUP_DEFENCE":   protocol.PosFaceUpDefense,
	"POS_FACEDOWN_DEFENSE": protocol.PosFaceDownDefense,
	"POS_FACEDOWN_DEFENCE": protocol.PosFaceDownDefense,
	"POS_FACEUP":           protocol.PosFaceUp,
	"POS_FACEDOWN":         protocol.PosFaceDown,
	"POS_ATTACK":           protocol.PosAttack,
	"POS_DEFENSE":          protocol.PosDefense,
}

// ParseLuaPuzzleFile parses a standard EDOPro/YGOPro .lua puzzle file into an ocgcore.StateConfig.
func ParseLuaPuzzleFile(path string) (*ParsedPuzzle, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseLuaPuzzle(filepath.Base(path), path, string(raw))
}

// ParseLuaPuzzle parses Lua puzzle source text into a ParsedPuzzle.
func ParseLuaPuzzle(name, path, src string) (*ParsedPuzzle, error) {
	p := &ParsedPuzzle{
		Name:      name,
		Path:      path,
		TurnLimit: 1,
		StateCfg: ocgcore.StateConfig{
			Seed:       [4]uint64{1337, 2674, 4011, 5348},
			Flags:      protocol.DuelModeMR5,
			LP:         [2]uint32{8000, 8000},
			TurnPlayer: 0,
		},
	}

	// Strip Lua line comments (-- ...) while preserving strings/code.
	var cleaned strings.Builder
	for _, line := range strings.Split(src, "\n") {
		if idx := strings.Index(line, "--"); idx >= 0 {
			line = line[:idx]
		}
		cleaned.WriteString(line)
		cleaned.WriteByte('\n')
	}
	text := cleaned.String()
	if strings.Contains(text, "DUEL_ATTACK_FIRST_TURN") {
		p.StateCfg.Flags |= protocol.DuelAttackFirstTurn
	}

	for _, m := range reSetPlayerInfo.FindAllStringSubmatch(text, -1) {
		player, err1 := parseLuaUint(m[1], nil)
		lp, err2 := parseLuaUint(m[2], nil)
		if err1 == nil && err2 == nil && player <= 1 {
			p.StateCfg.LP[player] = uint32(lp)
		}
	}

	for _, m := range reAddCard.FindAllStringSubmatch(text, -1) {
		code, err1 := parseLuaUint(m[1], nil)
		owner, err2 := parseLuaUint(m[2], nil)
		con, err3 := parseLuaUint(m[3], nil)
		loc, err4 := parseLuaUint(m[4], luaLocConstants)
		seq, err5 := parseLuaUint(m[5], nil)
		pos, err6 := parseLuaUint(m[6], luaPosConstants)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil {
			continue
		}
		if code == 0 || owner > 1 || con > 1 {
			continue
		}
		p.StateCfg.Cards = append(p.StateCfg.Cards, ocgcore.PlacedCard{
			Code:  uint32(code),
			Owner: uint8(owner),
			Con:   uint8(con),
			Loc:   uint32(loc),
			Seq:   uint32(seq),
			Pos:   uint32(pos),
		})
	}
	p.CardCount = len(p.StateCfg.Cards)

	if p.CardCount == 0 {
		p.Skipped = true
		p.SkipReason = "no Debug.AddCard entries found"
	} else if rePreEquip.MatchString(text) || rePreAddCounter.MatchString(text) {
		// StateConfig placement does not yet wire PreEquip / PreAddCounter hooks.
		p.Skipped = true
		p.SkipReason = "uses PreEquip/PreAddCounter (unsupported in StateConfig)"
	}
	_ = rePreSummon
	return p, nil
}

func parseLuaUint(expr string, table map[string]uint32) (uint64, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return 0, fmt.Errorf("empty expr")
	}
	// Handle bitwise OR expressions like POS_FACEUP_ATTACK|POS_FACEDOWN_DEFENSE
	if strings.Contains(s, "|") {
		var acc uint64
		for _, part := range strings.Split(s, "|") {
			v, err := parseLuaUint(part, table)
			if err != nil {
				return 0, err
			}
			acc |= v
		}
		return acc, nil
	}
	if table != nil {
		if v, ok := table[s]; ok {
			return uint64(v), nil
		}
	}
	return strconv.ParseUint(s, 0, 64)
}
