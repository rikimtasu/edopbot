package deckbuilder

import (
	"bufio"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"edopbot/internal/protocol"
	"edopbot/internal/search"
)

// ShuffledMain creates a seeded copy for one duel. The source order stays
// independent of the draw pile, including in the bot's own deck model.
func ShuffledMain(main []uint32, a, b uint64) []uint32 {
	cards := slices.Clone(main)
	rand.New(rand.NewPCG(a, b)).Shuffle(len(cards), func(i, j int) { cards[i], cards[j] = cards[j], cards[i] })
	return cards
}

// Deck represents a standard EDOPro/YGOPro .ydk decklist.
type Deck struct {
	Name  string   `json:"name"`
	Main  []uint32 `json:"main"`
	Extra []uint32 `json:"extra"`
	Side  []uint32 `json:"side"`
}

// Clone returns a deep copy of the deck.
func (d *Deck) Clone() *Deck {
	if d == nil {
		return nil
	}
	cp := &Deck{
		Name:  d.Name,
		Main:  make([]uint32, len(d.Main)),
		Extra: make([]uint32, len(d.Extra)),
		Side:  make([]uint32, len(d.Side)),
	}
	copy(cp.Main, d.Main)
	copy(cp.Extra, d.Extra)
	copy(cp.Side, d.Side)
	return cp
}

// ParseYDK parses a standard .ydk stream (#main, #extra, !side).
func ParseYDK(r io.Reader) (*Deck, error) {
	d := &Deck{}
	section := "main"
	sc := bufio.NewScanner(r)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\xef\xbb\xbf"))
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case lower == "#main":
			section = "main"
			continue
		case lower == "#extra":
			section = "extra"
			continue
		case lower == "!side":
			section = "side"
			continue
		case strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!"):
			continue
		}
		code64, err := strconv.ParseUint(line, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("ydk line %d: invalid card code %q", lineNo, line)
		}
		code := uint32(code64)
		switch section {
		case "main":
			d.Main = append(d.Main, code)
		case "extra":
			d.Extra = append(d.Extra, code)
		case "side":
			d.Side = append(d.Side, code)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return d, nil
}

// LoadYDK reads and parses a .ydk file from disk.
func LoadYDK(path string) (*Deck, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	d, err := ParseYDK(f)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", path, err)
	}
	d.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	return d, nil
}

// FormatYDK serializes d into standard EDOPro .ydk text format.
func FormatYDK(d *Deck) string {
	var sb strings.Builder
	sb.WriteString("#created by edopbot\n#main\n")
	for _, c := range d.Main {
		sb.WriteString(strconv.FormatUint(uint64(c), 10))
		sb.WriteByte('\n')
	}
	sb.WriteString("#extra\n")
	for _, c := range d.Extra {
		sb.WriteString(strconv.FormatUint(uint64(c), 10))
		sb.WriteByte('\n')
	}
	sb.WriteString("!side\n")
	for _, c := range d.Side {
		sb.WriteString(strconv.FormatUint(uint64(c), 10))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// SaveYDK writes d to path in .ydk format.
func SaveYDK(path string, d *Deck) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(FormatYDK(d)), 0o644)
}

// Validate checks standard Yu-Gi-Oh! deck legality rules (sizes, copy limits, known cards, main/extra placement).
func Validate(d *Deck, lookup *search.CardLookup) []string {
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
	checkList := func(list []uint32, expectExtra bool) {
		for _, code := range list {
			key := code
			if lookup != nil {
				cd := lookup.Get(code)
				if cd == nil {
					issues = append(issues, fmt.Sprintf("unknown card ID %d", code))
				} else {
					if cd.Alias != 0 {
						key = cd.Alias
					}
					isExtra := (cd.Type & (protocol.TypeFusion | protocol.TypeSynchro | protocol.TypeXyz | protocol.TypeLink)) != 0
					if expectExtra && !isExtra {
						issues = append(issues, fmt.Sprintf("non-Extra card %s (%d) in Extra Deck", cd.Name, code))
					} else if !expectExtra && isExtra {
						issues = append(issues, fmt.Sprintf("Extra Deck card %s (%d) in Main Deck", cd.Name, code))
					}
				}
			}
			counts[key]++
		}
	}
	checkList(d.Main, false)
	checkList(d.Extra, true)
	for _, code := range d.Side {
		key := code
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil && cd.Alias != 0 {
				key = cd.Alias
			}
		}
		counts[key]++
	}
	for code, cnt := range counts {
		if cnt > 3 {
			name := fmt.Sprintf("%d", code)
			if lookup != nil {
				if cd := lookup.Get(code); cd != nil {
					name = fmt.Sprintf("%s (%d)", cd.Name, code)
				}
			}
			issues = append(issues, fmt.Sprintf("exceeds 3-copy limit: %s has %d copies", name, cnt))
		}
	}
	return issues
}
