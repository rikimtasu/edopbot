package carddb

import (
	"database/sql"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"

	"edopbot/internal/protocol"
)

// ScriptIndex caches discovered Lua script paths by card ID and utility filename.
type ScriptIndex struct {
	RootDir    string
	ByCardID   map[uint32]string
	ByFileName map[string]string
}

// BaseScriptsDir returns the complete script library for EDOProMod's sparse
// DeltaBagooska overlay. Other layouts, including the classic profile, stand alone.
func BaseScriptsDir(scriptsDir string) string {
	dir := filepath.Clean(scriptsDir)
	root := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
	if !strings.EqualFold(dir, filepath.Join(root, "repositories", "delta-bagooska", "script")) {
		return ""
	}
	base := filepath.Join(root, "script")
	if info, err := os.Stat(base); err == nil && info.IsDir() {
		return base
	}
	return ""
}

// ScanScripts gives updated cards and helpers precedence over the base library.
func ScanScripts(scriptsDir string) (*ScriptIndex, error) {
	idx, err := scanScriptDir(scriptsDir)
	if err != nil {
		return nil, err
	}
	if base := BaseScriptsDir(scriptsDir); base != "" {
		fallback, err := scanScriptDir(base)
		if err != nil {
			return nil, err
		}
		maps.Copy(fallback.ByCardID, idx.ByCardID)
		maps.Copy(fallback.ByFileName, idx.ByFileName)
		fallback.RootDir = scriptsDir
		return fallback, nil
	}
	return idx, nil
}

func scanScriptDir(scriptsDir string) (*ScriptIndex, error) {
	idx := &ScriptIndex{
		RootDir:    scriptsDir,
		ByCardID:   make(map[uint32]string, 25000),
		ByFileName: make(map[string]string, 256),
	}

	// Priority order: official > unofficial > root > rush > skill > pre-release > pre-errata > goat
	priorityRank := func(rel string) int {
		rel = filepath.ToSlash(rel)
		switch {
		case strings.HasPrefix(rel, "official/"):
			return 1
		case strings.HasPrefix(rel, "unofficial/"):
			return 2
		case !strings.Contains(rel, "/"):
			return 3
		case strings.HasPrefix(rel, "rush/"):
			return 4
		case strings.HasPrefix(rel, "skill/"):
			return 5
		case strings.HasPrefix(rel, "pre-release/"):
			return 6
		case strings.HasPrefix(rel, "pre-errata/"):
			return 7
		case strings.HasPrefix(rel, "goat/"):
			return 8
		default:
			return 9
		}
	}

	bestRank := make(map[uint32]int, 25000)

	err := filepath.WalkDir(scriptsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".lua") {
			return nil
		}
		rel, err := filepath.Rel(scriptsDir, path)
		if err != nil {
			rel = name
		}
		if !strings.Contains(filepath.ToSlash(rel), "/") {
			idx.ByFileName[name] = path
		} else if _, exists := idx.ByFileName[name]; !exists {
			idx.ByFileName[name] = path
		}

		if strings.HasPrefix(name, "c") && strings.HasSuffix(name, ".lua") {
			numPart := strings.TrimSuffix(strings.TrimPrefix(name, "c"), ".lua")
			if id64, err := strconv.ParseUint(numPart, 10, 32); err == nil {
				id := uint32(id64)
				r := priorityRank(rel)
				if prev, ok := bestRank[id]; !ok || r < prev {
					bestRank[id] = r
					idx.ByCardID[id] = path
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("carddb: scan scripts: %w", err)
	}
	return idx, nil
}

// ResolveCardScript resolves c<id>.lua first, falling back to c<alias>.lua only if c<id>.lua is absent.
func (s *ScriptIndex) ResolveCardScript(id, alias uint32) (path string, viaAlias bool, ok bool) {
	if p, found := s.ByCardID[id]; found {
		return p, false, true
	}
	if alias != 0 {
		if p, found := s.ByCardID[alias]; found {
			return p, true, true
		}
	}
	return "", false, false
}

// LoadCardsCDB reads all rows from cards.cdb (datas JOIN texts) and unpacks setcodes, level, scales, and link markers.
func LoadCardsCDB(cdbPath string) ([]CardRecord, error) {
	db, err := sql.Open("sqlite", cdbPath+"?_pragma=busy_timeout(5000)&_pragma=query_only(ON)")
	if err != nil {
		return nil, fmt.Errorf("carddb: open %s: %w", cdbPath, err)
	}
	defer db.Close()

	const query = `
SELECT d.id, d.ot, d.alias, d.setcode, d.type, d.atk, d.def, d.level, d.race, d.attribute, d.category,
       COALESCE(t.name, ''), COALESCE(t.desc, ''),
       COALESCE(t.str1, ''), COALESCE(t.str2, ''), COALESCE(t.str3, ''), COALESCE(t.str4, ''),
       COALESCE(t.str5, ''), COALESCE(t.str6, ''), COALESCE(t.str7, ''), COALESCE(t.str8, ''),
       COALESCE(t.str9, ''), COALESCE(t.str10, ''), COALESCE(t.str11, ''), COALESCE(t.str12, ''),
       COALESCE(t.str13, ''), COALESCE(t.str14, ''), COALESCE(t.str15, ''), COALESCE(t.str16, '')
FROM datas d
JOIN texts t ON d.id = t.id
ORDER BY d.id;`

	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("carddb: query cards.cdb: %w", err)
	}
	defer rows.Close()

	records := make([]CardRecord, 0, 15000)
	for rows.Next() {
		var rec CardRecord
		var rawSC, rawRace, rawCat int64
		var rawLevel int64
		var rawAtk, rawDef int64
		var rawOT, rawAlias, rawType, rawAttr int64

		err := rows.Scan(
			&rec.ID, &rawOT, &rawAlias, &rawSC, &rawType, &rawAtk, &rawDef, &rawLevel,
			&rawRace, &rawAttr, &rawCat,
			&rec.Name, &rec.Desc,
			&rec.Strings[0], &rec.Strings[1], &rec.Strings[2], &rec.Strings[3],
			&rec.Strings[4], &rec.Strings[5], &rec.Strings[6], &rec.Strings[7],
			&rec.Strings[8], &rec.Strings[9], &rec.Strings[10], &rec.Strings[11],
			&rec.Strings[12], &rec.Strings[13], &rec.Strings[14], &rec.Strings[15],
		)
		if err != nil {
			return nil, fmt.Errorf("carddb: scan row: %w", err)
		}

		rec.OT = uint32(rawOT)
		rec.Alias = uint32(rawAlias)
		rec.Type = uint32(rawType)
		rec.ATK = int32(rawAtk)
		rec.DEF = int32(rawDef)
		rec.Attribute = uint32(rawAttr)
		rec.Race = uint64(rawRace)
		rec.Category = uint64(rawCat)

		usc := uint64(rawSC)
		for i := 0; i < 4; i++ {
			rec.Setcodes[i] = uint16((usc >> (16 * i)) & 0xffff)
		}

		if (rec.Type & protocol.TypeLink) != 0 {
			rec.LinkMarker = uint32(rec.DEF)
			rec.DEF = 0
		}

		rec.Level = uint32(uint64(rawLevel) & 0xff)
		rec.LScale = uint32((uint64(rawLevel) >> 24) & 0xff)
		rec.RScale = uint32((uint64(rawLevel) >> 16) & 0xff)

		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("carddb: rows err: %w", err)
	}
	return records, nil
}

// LoadCardStrings loads texts.str1..str16 from cards.cdb keyed by card ID.
func LoadCardStrings(cdbPath string) (map[uint32][16]string, error) {
	db, err := sql.Open("sqlite", cdbPath+"?_pragma=busy_timeout(5000)&_pragma=query_only(ON)")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	const query = `
SELECT id,
       COALESCE(str1, ''), COALESCE(str2, ''), COALESCE(str3, ''), COALESCE(str4, ''),
       COALESCE(str5, ''), COALESCE(str6, ''), COALESCE(str7, ''), COALESCE(str8, ''),
       COALESCE(str9, ''), COALESCE(str10, ''), COALESCE(str11, ''), COALESCE(str12, ''),
       COALESCE(str13, ''), COALESCE(str14, ''), COALESCE(str15, ''), COALESCE(str16, '')
FROM texts;`

	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uint32][16]string, 15000)
	for rows.Next() {
		var id uint32
		var s [16]string
		if err := rows.Scan(
			&id,
			&s[0], &s[1], &s[2], &s[3],
			&s[4], &s[5], &s[6], &s[7],
			&s[8], &s[9], &s[10], &s[11],
			&s[12], &s[13], &s[14], &s[15],
		); err != nil {
			return nil, err
		}
		out[id] = s
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
