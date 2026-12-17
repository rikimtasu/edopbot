package deckbuilder

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"edopbot/internal/carddb"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

//go:embed assets/lflists/*.lflist.conf
var embeddedLFLists embed.FS

//go:embed assets/md_released.json
var embeddedMDReleasedJSON []byte

const (
	FormatTCG  = "tcg"
	FormatOCG  = "ocg"
	FormatMD   = "md"
	FormatNone = "none"

	typeSkill uint32 = 0x08000000
)

// NormalizeFormat normalizes user format strings into "tcg", "ocg", "md", or "none".
func NormalizeFormat(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "tcg", "0tcg":
		return FormatTCG
	case "ocg":
		return FormatOCG
	case "md", "masterduel", "master-duel", "master duel", "master_duel":
		return FormatMD
	case "", "none", "unlimited", "na", "n/a", "no-banlist":
		return FormatNone
	default:
		return strings.ToLower(strings.TrimSpace(f))
	}
}

// Banlist represents one parsed EDOPro/ProjectIgnis .lflist.conf Forbidden/Limited list
// (optionally paired with a released card pool such as Master Duel's card pool).
type Banlist struct {
	Name         string          `json:"name"`
	Format       string          `json:"format"` // "tcg", "ocg", "md", or "none"
	Hash         uint32          `json:"hash"`
	Whitelist    bool            `json:"whitelist,omitempty"`
	Limits       map[uint32]int  `json:"-"`
	AllowedCards map[uint32]bool `json:"-"` // if non-nil (e.g. Master Duel), card must be in this set
}

// BanlistSummary is a compact JSON-friendly summary of a Banlist.
type BanlistSummary struct {
	Name          string `json:"name"`
	Format        string `json:"format"`
	Hash          uint32 `json:"hash"`
	Forbidden     int    `json:"forbidden"`
	Limited       int    `json:"limited"`
	SemiLimited   int    `json:"semi_limited"`
	ReleasedCount int    `json:"released_count,omitempty"`
}

// Summary computes card counts by restriction tier.
func (b *Banlist) Summary() BanlistSummary {
	if b == nil {
		return BanlistSummary{Name: "Unlimited (No Banlist)", Format: FormatNone}
	}
	s := BanlistSummary{
		Name:          b.Name,
		Format:        b.Format,
		Hash:          b.Hash,
		ReleasedCount: len(b.AllowedCards),
	}
	for _, lim := range b.Limits {
		switch lim {
		case 0:
			s.Forbidden++
		case 1:
			s.Limited++
		case 2:
			s.SemiLimited++
		}
	}
	return s
}

// UnlimitedBanlist returns a no-restriction banlist allowing up to 3 copies of official TCG/OCG cards.
func UnlimitedBanlist() *Banlist {
	return &Banlist{
		Name:   "Unlimited (No Banlist)",
		Format: FormatNone,
		Limits: map[uint32]int{},
	}
}

// MaxCopies returns the maximum legal copies (0..3) of card cd under this banlist,
// following third_party/edopro/gframe/deck_manager.cpp CheckCards + GetLimitationIterator.
func (b *Banlist) MaxCopies(cd *carddb.CardRecord) int {
	if cd == nil {
		return 0
	}
	if (cd.Type & (protocol.TypeToken | typeSkill)) != 0 {
		return 0
	}
	if cd.OT == 0 || cd.OT > 0x3 {
		return 0
	}
	if b == nil || b.Format == FormatNone {
		return 3
	}
	if !b.IsFormatLegal(cd) {
		return 0
	}

	if b.Limits != nil {
		if lim, ok := b.Limits[cd.ID]; ok {
			return clampLimit(lim)
		}
		if cd.Alias != 0 && !b.Whitelist {
			if lim, ok := b.Limits[cd.Alias]; ok {
				return clampLimit(lim)
			}
		}
	}
	if b.Whitelist {
		return 0
	}
	return 3
}

// IsFormatLegal checks whether cd belongs to this banlist's card pool (TCG, OCG, or Master Duel released pool).
func (b *Banlist) IsFormatLegal(cd *carddb.CardRecord) bool {
	if cd == nil || cd.OT == 0 || cd.OT > 0x3 {
		return false
	}
	if b == nil || b.Format == FormatNone {
		return true
	}
	switch b.Format {
	case FormatTCG:
		return (cd.OT & 0x2) != 0
	case FormatOCG:
		return (cd.OT & 0x1) != 0
	case FormatMD:
		if b.AllowedCards != nil {
			if b.AllowedCards[cd.ID] {
				return true
			}
			if cd.Alias != 0 && b.AllowedCards[cd.Alias] {
				return true
			}
			return false
		}
		return true
	default:
		return true
	}
}

func clampLimit(lim int) int {
	if lim < 0 {
		return 0
	}
	if lim > 3 {
		return 3
	}
	return lim
}

func inferFormatFromName(name string) string {
	up := strings.ToUpper(name)
	switch {
	case strings.Contains(up, "MASTER DUEL") || strings.Contains(up, "MASTERDUEL"):
		return FormatMD
	case strings.Contains(up, "TCG"):
		return FormatTCG
	case strings.Contains(up, "OCG"):
		return FormatOCG
	default:
		return FormatNone
	}
}

// ParseLFList parses an EDOPro/ProjectIgnis .lflist.conf stream (which may contain one or more lists).
func ParseLFList(r io.Reader) ([]*Banlist, error) {
	sc := bufio.NewScanner(r)
	var lists []*Banlist
	var cur *Banlist

	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\xef\xbb\xbf"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "!") {
			if cur != nil {
				lists = append(lists, cur)
			}
			name := strings.TrimSpace(line[1:])
			cur = &Banlist{
				Name:   name,
				Format: inferFormatFromName(name),
				Hash:   0x7dfcee6a,
				Limits: make(map[uint32]int, 256),
			}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "$whitelist") {
			cur.Whitelist = true
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		code64, err := strconv.ParseUint(fields[0], 10, 32)
		if err != nil || code64 == 0 {
			continue
		}
		cnt, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		code := uint32(code64)
		cur.Limits[code] = cnt
		if cnt >= 0 && cnt <= 3 {
			u := uint32(cnt)
			cur.Hash = cur.Hash ^ ((code << 18) | (code >> 14)) ^ ((code << (27 + u)) | (code >> (5 - u)))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if cur != nil {
		lists = append(lists, cur)
	}
	return lists, nil
}

// BanlistCatalog holds loaded TCG, OCG, and custom banlists (embedded defaults + optional disk overrides).
type BanlistCatalog struct {
	Lists []*Banlist
	ByKey map[string]*Banlist // keyed by normalized format ("tcg", "ocg", "none") and exact lowercased name
}

// LoadBanlistCatalog loads embedded latest TCG/OCG banlists and overlays any *.lflist.conf files
// found in dir (e.g. "./data/lflists"). Non-existent dir is ignored gracefully.
func LoadBanlistCatalog(dir string) (*BanlistCatalog, error) {
	cat := &BanlistCatalog{
		ByKey: make(map[string]*Banlist),
	}
	addList := func(bl *Banlist) {
		if bl == nil {
			return
		}
		// Replace existing entry with same format if newer/disk override arrives
		replaced := false
		for i, existing := range cat.Lists {
			if existing.Name == bl.Name || (bl.Format != FormatNone && existing.Format == bl.Format) {
				cat.Lists[i] = bl
				replaced = true
				break
			}
		}
		if !replaced {
			cat.Lists = append(cat.Lists, bl)
		}
		cat.ByKey[strings.ToLower(bl.Name)] = bl
		if bl.Format != FormatNone {
			cat.ByKey[bl.Format] = bl
		}
	}

	// 1. Load embedded defaults
	entries, err := embeddedLFLists.ReadDir("assets/lflists")
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".conf") {
				continue
			}
			raw, rerr := embeddedLFLists.ReadFile("assets/lflists/" + e.Name())
			if rerr != nil {
				continue
			}
			parsed, perr := ParseLFList(bytes.NewReader(raw))
			if perr == nil {
				seenFmt := make(map[string]bool)
				for _, bl := range parsed {
					if bl.Format != FormatNone && seenFmt[bl.Format] {
						cat.ByKey[strings.ToLower(bl.Name)] = bl
						continue
					}
					if bl.Format != FormatNone {
						seenFmt[bl.Format] = true
					}
					addList(bl)
				}
			}
		}
	}

	// 2. Overlay any local .lflist.conf files in dir
	if dir != "" {
		if diskEntries, derr := os.ReadDir(dir); derr == nil {
			sort.Slice(diskEntries, func(i, j int) bool { return diskEntries[i].Name() < diskEntries[j].Name() })
			for _, e := range diskEntries {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".conf") {
					continue
				}
				f, ferr := os.Open(filepath.Join(dir, e.Name()))
				if ferr != nil {
					continue
				}
				parsed, perr := ParseLFList(f)
				f.Close()
				if perr != nil {
					return nil, fmt.Errorf("parse %s: %w", e.Name(), perr)
				}
				seenFmt := make(map[string]bool)
				for _, bl := range parsed {
					if bl.Format != FormatNone && seenFmt[bl.Format] {
						cat.ByKey[strings.ToLower(bl.Name)] = bl
						continue
					}
					if bl.Format != FormatNone {
						seenFmt[bl.Format] = true
					}
					addList(bl)
				}
			}
		}
	}

	// Load Master Duel released card pool (embedded default + optional disk override next to dir)
	mdPool := loadMDReleasedPool(dir)
	for _, bl := range cat.Lists {
		if bl.Format == FormatMD && len(mdPool) > 0 {
			bl.AllowedCards = mdPool
		}
	}

	unlim := UnlimitedBanlist()
	cat.Lists = append(cat.Lists, unlim)
	cat.ByKey[FormatNone] = unlim
	cat.ByKey["unlimited"] = unlim
	cat.ByKey["none"] = unlim

	// Sort deterministically: TCG, OCG, Master Duel, others, Unlimited
	sort.SliceStable(cat.Lists, func(i, j int) bool {
		rank := func(f string) int {
			switch f {
			case FormatTCG:
				return 0
			case FormatOCG:
				return 1
			case FormatMD:
				return 2
			case FormatNone:
				return 99
			default:
				return 50
			}
		}
		ri, rj := rank(cat.Lists[i].Format), rank(cat.Lists[j].Format)
		if ri != rj {
			return ri < rj
		}
		return cat.Lists[i].Name < cat.Lists[j].Name
	})

	return cat, nil
}

func loadMDReleasedPool(lflistsDir string) map[uint32]bool {
	raw := embeddedMDReleasedJSON
	if lflistsDir != "" {
		candidates := []string{
			filepath.Join(lflistsDir, "md_released.json"),
			filepath.Join(filepath.Dir(filepath.Clean(lflistsDir)), "md_released.json"),
		}
		for _, p := range candidates {
			if diskRaw, err := os.ReadFile(p); err == nil && len(diskRaw) > 0 {
				raw = diskRaw
				break
			}
		}
	}
	var file struct {
		Cards []uint32 `json:"cards"`
	}
	if err := json.Unmarshal(raw, &file); err != nil || len(file.Cards) == 0 {
		return nil
	}
	pool := make(map[uint32]bool, len(file.Cards))
	for _, c := range file.Cards {
		pool[c] = true
	}
	return pool
}

// Get returns the matching Banlist by format ("tcg", "ocg", "none") or exact name.
func (c *BanlistCatalog) Get(key string) *Banlist {
	if c == nil {
		return UnlimitedBanlist()
	}
	norm := NormalizeFormat(key)
	if bl, ok := c.ByKey[norm]; ok {
		return bl
	}
	if bl, ok := c.ByKey[strings.ToLower(strings.TrimSpace(key))]; ok {
		return bl
	}
	return UnlimitedBanlist()
}

// Summaries returns JSON-ready summaries of all available banlists.
func (c *BanlistCatalog) Summaries() []BanlistSummary {
	if c == nil {
		return []BanlistSummary{UnlimitedBanlist().Summary()}
	}
	out := make([]BanlistSummary, 0, len(c.Lists))
	for _, bl := range c.Lists {
		out = append(out, bl.Summary())
	}
	return out
}

// ValidateWithBanlist checks standard Yu-Gi-Oh! deck legality AND exact EDOPro banlist/format rules.
func ValidateWithBanlist(d *Deck, lookup *search.CardLookup, bl *Banlist) []string {
	var issues []string
	if len(d.Main) < 40 || len(d.Main) > 60 {
		issues = append(issues, fmt.Sprintf("main deck size %d outside [40, 60]", len(d.Main)))
	}
	if len(d.Extra) > 15 {
		issues = append(issues, fmt.Sprintf("extra deck size %d exceeds 15", len(d.Extra)))
	}
	if len(d.Side) > 15 {
		issues = append(issues, fmt.Sprintf("side deck size %d exceeds 15", len(d.Side)))
	}

	counts := make(map[uint32]int)
	limitByKey := make(map[uint32]int)
	nameByKey := make(map[uint32]string)
	seenFormatErr := make(map[uint32]bool)

	checkSection := func(list []uint32, section string) {
		for _, code := range list {
			key := code
			maxLim := 3
			name := fmt.Sprintf("%d", code)
			if lookup != nil {
				cd := lookup.Get(code)
				if cd == nil {
					issues = append(issues, fmt.Sprintf("unknown card ID %d", code))
				} else {
					name = fmt.Sprintf("%s (%d)", cd.Name, code)
					if cd.Alias != 0 {
						key = cd.Alias
					}
					isExtra := (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
					if section == "extra" && !isExtra {
						issues = append(issues, fmt.Sprintf("non-Extra card %s in Extra Deck", name))
					} else if section == "main" && isExtra {
						issues = append(issues, fmt.Sprintf("Extra Deck card %s in Main Deck", name))
					}
					if bl != nil && bl.Format != FormatNone {
						if !bl.IsFormatLegal(cd) {
							if !seenFormatErr[code] {
								seenFormatErr[code] = true
								switch bl.Format {
								case FormatTCG:
									issues = append(issues, fmt.Sprintf("not legal in TCG (OCG-only/unofficial): %s", name))
								case FormatOCG:
									issues = append(issues, fmt.Sprintf("not legal in OCG (TCG-only/unofficial): %s", name))
								case FormatMD:
									issues = append(issues, fmt.Sprintf("not released in Master Duel: %s", name))
								default:
									issues = append(issues, fmt.Sprintf("not legal in %s: %s", bl.Name, name))
								}
							}
							maxLim = 0
						} else {
							maxLim = bl.MaxCopies(cd)
						}
					}
				}
			}
			counts[key]++
			if prev, ok := limitByKey[key]; !ok || maxLim < prev {
				limitByKey[key] = maxLim
			}
			if _, ok := nameByKey[key]; !ok {
				nameByKey[key] = name
			}
		}
	}

	checkSection(d.Main, "main")
	checkSection(d.Extra, "extra")
	checkSection(d.Side, "side")

	var keys []uint32
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	for _, key := range keys {
		cnt := counts[key]
		lim := limitByKey[key]
		if cnt > lim {
			switch lim {
			case 0:
				if !seenFormatErr[key] {
					issues = append(issues, fmt.Sprintf("Forbidden (%s): %s (found %d)", banlistLabel(bl), nameByKey[key], cnt))
				}
			case 1:
				issues = append(issues, fmt.Sprintf("Limited to 1 (%s): %s (found %d)", banlistLabel(bl), nameByKey[key], cnt))
			case 2:
				issues = append(issues, fmt.Sprintf("Semi-Limited to 2 (%s): %s (found %d)", banlistLabel(bl), nameByKey[key], cnt))
			default:
				issues = append(issues, fmt.Sprintf("exceeds 3-copy limit: %s has %d copies", nameByKey[key], cnt))
			}
		}
	}
	return issues
}

func banlistLabel(bl *Banlist) string {
	if bl == nil {
		return "Unlimited"
	}
	return bl.Name
}

// RepairDeckForBanlist returns a copy of d with forbidden/wrong-format cards removed and
// over-limit copies trimmed across Main -> Extra -> Side, plus human-readable notes.
// If Main drops below 40, it pads back to 40 with format-legal staples.
func RepairDeckForBanlist(d *Deck, lookup *search.CardLookup, bl *Banlist) (*Deck, []string) {
	if d == nil {
		return nil, nil
	}
	out := &Deck{
		Name:  d.Name,
		Main:  make([]uint32, 0, len(d.Main)),
		Extra: make([]uint32, 0, len(d.Extra)),
		Side:  make([]uint32, 0, len(d.Side)),
	}
	used := make(map[uint32]int)
	aliasCap := make(map[uint32]int)
	var notes []string

	filterSection := func(src []uint32, section string, capLen int) []uint32 {
		dst := make([]uint32, 0, len(src))
		for _, code := range src {
			if capLen > 0 && len(dst) >= capLen {
				continue
			}
			cd := lookup.Get(code)
			if cd == nil {
				notes = append(notes, fmt.Sprintf("Removed unknown card %d from %s", code, section))
				continue
			}
			isExtra := (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
			if section == "main" && isExtra {
				notes = append(notes, fmt.Sprintf("Removed Extra Deck card %s from Main", cd.Name))
				continue
			}
			if section == "extra" && !isExtra {
				notes = append(notes, fmt.Sprintf("Removed Main Deck card %s from Extra", cd.Name))
				continue
			}
			maxLim := 3
			if bl != nil {
				maxLim = bl.MaxCopies(cd)
			}
			key := cardAliasKey(cd)
			if maxLim == 0 {
				notes = append(notes, fmt.Sprintf("Removed %s (%s): illegal on %s", cd.Name, section, banlistLabel(bl)))
				continue
			}
			effCap := maxLim
			if prevCap, ok := aliasCap[key]; ok && prevCap < effCap {
				effCap = prevCap
			}
			if used[key] >= effCap {
				notes = append(notes, fmt.Sprintf("Trimmed extra copy of %s (%s): limit %d on %s", cd.Name, section, effCap, banlistLabel(bl)))
				continue
			}
			aliasCap[key] = effCap
			used[key]++
			dst = append(dst, code)
		}
		return dst
	}

	out.Main = filterSection(d.Main, "main", 60)
	out.Extra = filterSection(d.Extra, "extra", 15)
	out.Side = filterSection(d.Side, "side", 15)

	// Pad Main back up to 40 if trimming dropped it below 40
	if len(out.Main) < 40 {
		staples := FilterCompatibleStaples(formatMainStaples(bl), out, lookup)
		for _, code := range staples {
			if len(out.Main) >= 40 {
				break
			}
			if !StapleCompatibleWithDeck(code, out, lookup) {
				continue
			}
			cd := lookup.Get(code)
			if cd == nil {
				continue
			}
			maxLim := 3
			if bl != nil {
				maxLim = bl.MaxCopies(cd)
			}
			key := cardAliasKey(cd)
			for used[key] < maxLim && len(out.Main) < 40 {
				out.Main = append(out.Main, code)
				used[key]++
				notes = append(notes, fmt.Sprintf("Added legal staple %s to reach 40-card Main", cd.Name))
			}
		}
	}
	return out, notes
}

func cardAliasKey(cd *carddb.CardRecord) uint32 {
	if cd == nil {
		return 0
	}
	if cd.Alias != 0 {
		return cd.Alias
	}
	return cd.ID
}
