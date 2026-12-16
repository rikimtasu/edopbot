package deckbuilder

import (
	"bufio"
	"bytes"
	"database/sql"
	_ "embed"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"edopbot/internal/carddb"
	_ "modernc.org/sqlite"
)

//go:embed assets/strings_en.conf
var embeddedStringsEN []byte

//go:embed assets/strings_ja.conf
var embeddedStringsJA []byte

// OfflineCardText holds localized card name and effect text read from a local YGOPro/EDOPro .cdb file.
type OfflineCardText struct {
	Code uint32 `json:"code"`
	Name string `json:"name"`
	Desc string `json:"desc"`
}

// ArchetypeOption represents one official setcode archetype with English and Japanese labels.
type ArchetypeOption struct {
	Setcode uint16 `json:"setcode"`
	NameEN  string `json:"name_en"`
	NameJA  string `json:"name_ja,omitempty"`
}

// OfflineLocaleData stores 100% offline Japanese card names/texts (from local cards_ja.cdb)
// and English/Japanese archetype setnames (from strings_en.conf / strings_ja.conf).
// Zero network requests are ever performed at runtime.
type OfflineLocaleData struct {
	JACDBPath  string
	JA         map[uint32]OfflineCardText
	SetnamesEN map[uint16]string
	SetnamesJA map[uint16]string
}

// LoadOfflineLocaleData loads offline Japanese card texts from a local SQLite .cdb file
// (e.g. ./data/cards_ja.cdb) and English/Japanese setcode archetype names from local strings.conf
// files (falling back to embedded assets). Never fails if cards_ja.cdb is absent.
func LoadOfflineLocaleData(jaCDBPath, enStringsPath, jaStringsPath string) *OfflineLocaleData {
	d := &OfflineLocaleData{
		JA:         make(map[uint32]OfflineCardText),
		SetnamesEN: make(map[uint16]string, 700),
		SetnamesJA: make(map[uint16]string, 700),
	}

	// 1. Load English & Japanese setcode archetype names (disk override -> embedded fallback).
	if raw, err := os.ReadFile(enStringsPath); err == nil && len(raw) > 0 {
		parseSetnames(bytes.NewReader(raw), d.SetnamesEN)
	} else {
		parseSetnames(bytes.NewReader(embeddedStringsEN), d.SetnamesEN)
	}
	if raw, err := os.ReadFile(jaStringsPath); err == nil && len(raw) > 0 {
		parseSetnames(bytes.NewReader(raw), d.SetnamesJA)
	} else {
		parseSetnames(bytes.NewReader(embeddedStringsJA), d.SetnamesJA)
	}

	// 2. Load offline Japanese card names & texts from SQLite .cdb if available.
	candidates := []string{jaCDBPath}
	if strings.TrimSpace(jaCDBPath) == "" {
		candidates = []string{
			"./data/cards_ja.cdb",
			"./data/ja-JP/cards.cdb",
		}
	} else {
		dir := filepath.Dir(jaCDBPath)
		candidates = append(candidates,
			filepath.Join(dir, "ja-JP", "cards.cdb"),
			filepath.Join(dir, "cards_jp.cdb"),
		)
	}
	for _, p := range candidates {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() || st.Size() == 0 {
			continue
		}
		if err := d.loadTextsFromCDB(p); err == nil && len(d.JA) > 0 {
			d.JACDBPath = p
			break
		}
	}
	return d
}

func (d *OfflineLocaleData) loadTextsFromCDB(cdbPath string) error {
	dsn := cdbPath + "?_pragma=busy_timeout(5000)&_pragma=query_only(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()

	rows, err := db.Query(`SELECT id, name, desc FROM texts;`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var id uint32
		var name, desc sql.NullString
		if err := rows.Scan(&id, &name, &desc); err != nil {
			continue
		}
		if id == 0 {
			continue
		}
		d.JA[id] = OfflineCardText{
			Code: id,
			Name: strings.TrimSpace(name.String),
			Desc: strings.TrimSpace(desc.String),
		}
	}
	return rows.Err()
}

func parseSetnames(r io.Reader, dst map[uint16]string) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\xef\xbb\xbf"))
		if !strings.HasPrefix(line, "!setname ") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, "!setname "))
		sp := strings.IndexAny(rest, " \t")
		if sp <= 0 {
			continue
		}
		hexStr := strings.TrimSpace(rest[:sp])
		name := strings.TrimSpace(rest[sp+1:])
		if tab := strings.IndexByte(name, '\t'); tab >= 0 {
			name = strings.TrimSpace(name[:tab])
		}
		if name == "" {
			continue
		}
		v, err := strconv.ParseUint(hexStr, 0, 16)
		if err != nil || v == 0 {
			continue
		}
		dst[uint16(v)] = name
	}
}

// GetJA returns the offline Japanese card name and effect text for passcode.
func (d *OfflineLocaleData) GetJA(code uint32) (OfflineCardText, bool) {
	if d == nil || code == 0 {
		return OfflineCardText{}, false
	}
	t, ok := d.JA[code]
	return t, ok
}

// JACount returns how many Japanese card texts are loaded offline.
func (d *OfflineLocaleData) JACount() int {
	if d == nil {
		return 0
	}
	return len(d.JA)
}

// CardArchetypes resolves a card's Setcodes into readable English and Japanese archetype names.
func (d *OfflineLocaleData) CardArchetypes(cd *carddb.CardRecord) (en []string, ja []string) {
	if d == nil || cd == nil {
		return nil, nil
	}
	seenEN := make(map[string]bool)
	seenJA := make(map[string]bool)
	for _, sc := range cd.Setcodes {
		if sc == 0 {
			continue
		}
		if name := d.SetnamesEN[sc]; name != "" && !seenEN[name] {
			seenEN[name] = true
			en = append(en, name)
		} else if baseName := d.SetnamesEN[sc&0x0fff]; baseName != "" && !seenEN[baseName] {
			seenEN[baseName] = true
			en = append(en, baseName)
		}
		if name := d.SetnamesJA[sc]; name != "" && !seenJA[name] {
			seenJA[name] = true
			ja = append(ja, name)
		} else if baseName := d.SetnamesJA[sc&0x0fff]; baseName != "" && !seenJA[baseName] {
			seenJA[baseName] = true
			ja = append(ja, baseName)
		}
	}
	return en, ja
}

// AllArchetypes returns all official setcode archetypes sorted alphabetically by English name.
func (d *OfflineLocaleData) AllArchetypes() []ArchetypeOption {
	if d == nil {
		return nil
	}
	seen := make(map[string]bool, len(d.SetnamesEN))
	out := make([]ArchetypeOption, 0, len(d.SetnamesEN))
	for sc, en := range d.SetnamesEN {
		en = strings.TrimSpace(en)
		if en == "" {
			continue
		}
		low := strings.ToLower(en)
		if seen[low] {
			continue
		}
		seen[low] = true
		out = append(out, ArchetypeOption{
			Setcode: sc,
			NameEN:  en,
			NameJA:  d.SetnamesJA[sc],
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].NameEN) < strings.ToLower(out[j].NameEN)
	})
	return out
}

// ContainsJapanese returns true if s contains any Hiragana, Katakana, or CJK Unified Ideographs.
func ContainsJapanese(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x309F) || // Hiragana
			(r >= 0x30A0 && r <= 0x30FF) || // Katakana
			(r >= 0x4E00 && r <= 0x9FFF) || // CJK Unified Ideographs
			(r >= 0x3400 && r <= 0x4DBF) || // CJK Ext A
			(r >= 0xFF66 && r <= 0xFF9F) { // Half-width Katakana
			return true
		}
	}
	return false
}

// KatakanaToHiragana converts full-width Katakana (ァ..ヶ) to Hiragana (ぁ..ゖ).
func KatakanaToHiragana(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x30A1 && r <= 0x30F6 {
			b.WriteRune(r - 0x60)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// HiraganaToKatakana converts Hiragana (ぁ..ゖ) to full-width Katakana (ァ..ヶ).
func HiraganaToKatakana(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x3041 && r <= 0x3096 {
			b.WriteRune(r + 0x60)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeSearchText folds full-width ASCII/spaces to half-width lowercase and Katakana to Hiragana
// so English, Romaji, Hiragana, and Katakana queries match consistently offline.
func NormalizeSearchText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 0x3000: // Ideographic space
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E: // Full-width ASCII
			r = r - 0xFEE0
			if r >= 'A' && r <= 'Z' {
				r = r - 'A' + 'a'
			}
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r - 'A' + 'a')
		case r >= 0x30A1 && r <= 0x30F6: // Katakana -> Hiragana
			b.WriteRune(r - 0x60)
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}
