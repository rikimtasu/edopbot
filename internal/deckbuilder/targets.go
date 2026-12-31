package deckbuilder

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// Only reject mandatory opening operations with an unambiguous source.
// Other effects, optional triggers and alternative locations are advisory.
var requiredTarget = regexp.MustCompile(`^(?:[^.;:\n]+;\s*)?(?:add|send|banish|special summon|set|place|reveal) (?:1 |a |an )?("[^"\n]+"(?: or (?:1 )?"[^"\n]+")*|level \d+(?: or (?:lower|higher))?(?: [a-z-]+){0,2}|fusion|xyz|synchro|link)( monster| card| spell/trap| spell| trap)?(?: directly)? from your (main |extra |hand or )?deck\b`)

func targetMatches(c *carddb.CardRecord, names, kind string, lookup *search.CardLookup) bool {
	if c == nil {
		return false
	}
	if a := lookup.Get(c.Alias); a != nil {
		c = a
	}
	switch kind {
	case " monster":
		if c.Type&protocol.TypeMonster == 0 {
			return false
		}
	case " spell":
		if c.Type&protocol.TypeSpell == 0 {
			return false
		}
	case " trap":
		if c.Type&protocol.TypeTrap == 0 {
			return false
		}
	case " spell/trap":
		if c.Type&(protocol.TypeSpell|protocol.TypeTrap) == 0 {
			return false
		}
	}
	if strings.HasPrefix(names, "level ") {
		if c.Type&protocol.TypeMonster == 0 {
			return false
		}
		parts := strings.Fields(names)
		level, _ := strconv.Atoi(parts[1])
		lv := int(c.Level & 255)
		if lv < level && !strings.Contains(names, " or lower") || lv > level && !strings.Contains(names, " or higher") {
			return false
		}
		for _, word := range parts[2:] {
			if attr := parseAttributeFilter(word); attr != 0 && c.Attribute&attr == 0 {
				return false
			}
			if race := parseRaceFilter(word); race != 0 && c.Race&race == 0 {
				return false
			}
		}
		return true
	}
	if !strings.HasPrefix(names, `"`) {
		return c.Type&map[string]uint32{"fusion": protocol.TypeFusion, "xyz": protocol.TypeXyz, "synchro": protocol.TypeSynchro, "link": protocol.TypeLink}[names] != 0
	}
	for _, name := range strings.Split(strings.ReplaceAll(names, " or 1 ", " or "), `" or "`) {
		name = strings.Trim(name, `"`)
		if c.LowerName() == name || kind != "" && strings.Contains(c.LowerName(), name) {
			return true
		}
	}
	return false
}

func checkBuildTargets(d *Deck, lookup *search.CardLookup) error {
	_, err := missingBuildTarget(d, lookup)
	return err
}

// Return the offending Main Deck slot so a freeform build can backfill it.
func missingBuildTarget(d *Deck, lookup *search.CardLookup) (int, error) {
	if d == nil {
		return -1, nil
	}
	for section, cards := range [][]uint32{d.Main, d.Extra} {
		for i, id := range cards {
			c := lookup.Get(id)
			if c == nil {
				continue
			}
			text := strings.TrimSpace(c.LowerDesc())
			m := requiredTarget.FindStringSubmatch(text)
			if m == nil || strings.HasPrefix(text, "you can ") {
				continue
			}
			tail := text[len(m[0]):]
			if strings.HasPrefix(tail, " or ") || strings.HasPrefix(tail, ", or ") {
				continue
			}
			pool, zone, target := d.Main, "Main Deck", 0
			if m[3] == "extra " {
				pool, zone, target = d.Extra, "Extra Deck", 1
			}
			found := false
			for j, other := range pool {
				if section == target && i == j {
					continue
				}
				if targetMatches(lookup.Get(other), m[1], m[2], lookup) {
					found = true
					break
				}
			}
			if !found {
				if section != 0 {
					i = -1
				}
				return i, fmt.Errorf("autobuild: %s needs %s%s in the %s", c.Name, m[1], m[2], zone)
			}
		}
	}
	return -1, nil
}
