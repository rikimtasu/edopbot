package carddb

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// BuildSynergyEdges computes direct_name and archetype_series edges across all cards.
func BuildSynergyEdges(cards []CardRecord) []SynergyEdge {
	exists := make(map[uint32]struct{}, len(cards))
	// Bucket cards by base archetype (sc & 0x0fff) so archetype matching is fast and exact.
	byBaseSeries := make(map[uint16][]int, 1024)
	for i := range cards {
		exists[cards[i].ID] = struct{}{}
		seenBase := make(map[uint16]struct{}, 4)
		for _, sc := range cards[i].Setcodes {
			if sc == 0 {
				continue
			}
			base := sc & 0x0fff
			if _, ok := seenBase[base]; !ok {
				seenBase[base] = struct{}{}
				byBaseSeries[base] = append(byBaseSeries[base], i)
			}
		}
	}

	edges := make([]SynergyEdge, 0, len(cards)*4)
	for i := range cards {
		srcID := cards[i].ID
		for _, targetID := range cards[i].Analysis.ListedNames {
			if targetID == 0 || targetID == srcID {
				continue
			}
			if _, ok := exists[targetID]; ok {
				edges = append(edges, SynergyEdge{
					SrcID:  srcID,
					DstID:  targetID,
					Kind:   "direct_name",
					Weight: 1.0,
				})
			}
		}

		if len(cards[i].Analysis.ListedSeries) > 0 {
			seenDst := make(map[uint32]struct{})
			for _, qSC := range cards[i].Analysis.ListedSeries {
				if qSC == 0 {
					continue
				}
				for _, candIdx := range byBaseSeries[qSC&0x0fff] {
					dst := &cards[candIdx]
					if dst.ID == srcID {
						continue
					}
					if _, dup := seenDst[dst.ID]; dup {
						continue
					}
					matched := false
					for _, cardSC := range dst.Setcodes {
						if MatchesSetcode(cardSC, qSC) {
							matched = true
							break
						}
					}
					if matched {
						seenDst[dst.ID] = struct{}{}
						edges = append(edges, SynergyEdge{
							SrcID:  srcID,
							DstID:  dst.ID,
							Kind:   "archetype_series",
							Weight: 0.6,
						})
					}
				}
			}
		}
	}
	return edges
}

// WriteIndexDB writes cards, card_effects, listed_names, listed_series, and synergy_edges to outPath.
func WriteIndexDB(outPath string, cards []CardRecord, edges []SynergyEdge) (retErr error) {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("carddb: mkdir %s: %w", filepath.Dir(outPath), err)
	}
	// Remove previous DB + WAL/SHM to ensure a clean rebuild.
	for _, stalePath := range []string{outPath, outPath + "-wal", outPath + "-shm"} {
		if err := os.Remove(stalePath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("carddb: remove previous database artifact %s: %w", stalePath, err)
		}
	}

	db, err := sql.Open("sqlite", outPath)
	if err != nil {
		return fmt.Errorf("carddb: open output db: %w", err)
	}
	defer func() {
		if err := db.Close(); err != nil && retErr == nil {
			retErr = fmt.Errorf("carddb: close output db: %w", err)
		}
	}()

	const schema = `
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
CREATE TABLE cards (
	id            INTEGER PRIMARY KEY,
	ot            INTEGER NOT NULL,
	alias         INTEGER NOT NULL,
	setcode0      INTEGER NOT NULL,
	setcode1      INTEGER NOT NULL,
	setcode2      INTEGER NOT NULL,
	setcode3      INTEGER NOT NULL,
	type          INTEGER NOT NULL,
	atk           INTEGER NOT NULL,
	def           INTEGER NOT NULL,
	level         INTEGER NOT NULL,
	lscale        INTEGER NOT NULL,
	rscale        INTEGER NOT NULL,
	link_marker   INTEGER NOT NULL,
	race          INTEGER NOT NULL,
	attribute     INTEGER NOT NULL,
	category      INTEGER NOT NULL,
	name          TEXT NOT NULL,
	desc          TEXT NOT NULL,
	script_path   TEXT NOT NULL,
	via_alias     INTEGER NOT NULL,
	role_mask     INTEGER NOT NULL,
	s_starter     REAL NOT NULL,
	s_extender    REAL NOT NULL,
	s_handtrap    REAL NOT NULL,
	s_negate      REAL NOT NULL,
	s_omninegate  REAL NOT NULL,
	s_quick       REAL NOT NULL,
	s_breaker     REAL NOT NULL,
	s_floodgate   REAL NOT NULL,
	s_draw        REAL NOT NULL,
	s_gy          REAL NOT NULL,
	s_boss        REAL NOT NULL,
	s_locks_extra REAL NOT NULL,
	summon_procs  TEXT NOT NULL
);
CREATE TABLE card_effects (
	card_id          INTEGER NOT NULL,
	eff_index        INTEGER NOT NULL,
	var_name         TEXT NOT NULL,
	cloned_from      TEXT NOT NULL,
	type_expr        TEXT NOT NULL,
	code_expr        TEXT NOT NULL,
	category_expr    TEXT NOT NULL,
	property_expr    TEXT NOT NULL,
	range_expr       TEXT NOT NULL,
	target_range     TEXT NOT NULL,
	count_limit      TEXT NOT NULL,
	locks_extra_deck INTEGER NOT NULL,
	effect_ir        TEXT NOT NULL,
	PRIMARY KEY (card_id, eff_index)
);
CREATE TABLE card_listed_names (
	card_id     INTEGER NOT NULL,
	listed_id   INTEGER NOT NULL,
	PRIMARY KEY (card_id, listed_id)
);
CREATE TABLE card_listed_series (
	card_id     INTEGER NOT NULL,
	setcode     INTEGER NOT NULL,
	PRIMARY KEY (card_id, setcode)
);
CREATE TABLE synergy_edges (
	src_id  INTEGER NOT NULL,
	dst_id  INTEGER NOT NULL,
	kind    TEXT NOT NULL,
	weight  REAL NOT NULL,
	PRIMARY KEY (src_id, dst_id, kind)
);
CREATE INDEX idx_cards_role_mask ON cards(role_mask);
CREATE INDEX idx_synergy_src ON synergy_edges(src_id);
CREATE INDEX idx_synergy_dst ON synergy_edges(dst_id);
`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("carddb: create schema: %w", err)
	}

	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("carddb: begin tx: %w", err)
	}
	defer tx.Rollback()

	stmtCard, err := tx.Prepare(`
INSERT INTO cards (
	id, ot, alias, setcode0, setcode1, setcode2, setcode3,
	type, atk, def, level, lscale, rscale, link_marker, race, attribute, category,
	name, desc, script_path, via_alias, role_mask,
	s_starter, s_extender, s_handtrap, s_negate, s_omninegate, s_quick,
	s_breaker, s_floodgate, s_draw, s_gy, s_boss, s_locks_extra, summon_procs
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?);`)
	if err != nil {
		return err
	}
	defer stmtCard.Close()

	stmtEff, err := tx.Prepare(`
INSERT INTO card_effects (
	card_id, eff_index, var_name, cloned_from, type_expr, code_expr, category_expr,
	property_expr, range_expr, target_range, count_limit, locks_extra_deck, effect_ir
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?);`)
	if err != nil {
		return err
	}
	defer stmtEff.Close()

	stmtName, err := tx.Prepare(`INSERT OR IGNORE INTO card_listed_names (card_id, listed_id) VALUES (?,?);`)
	if err != nil {
		return err
	}
	defer stmtName.Close()

	stmtSeries, err := tx.Prepare(`INSERT OR IGNORE INTO card_listed_series (card_id, setcode) VALUES (?,?);`)
	if err != nil {
		return err
	}
	defer stmtSeries.Close()

	stmtEdge, err := tx.Prepare(`INSERT OR IGNORE INTO synergy_edges (src_id, dst_id, kind, weight) VALUES (?,?,?,?);`)
	if err != nil {
		return err
	}
	defer stmtEdge.Close()

	for i := range cards {
		c := &cards[i]
		procsJSON, err := json.Marshal(c.Analysis.SummonProcs)
		if err != nil {
			return fmt.Errorf("marshal summon procedures for card %d: %w", c.ID, err)
		}
		viaAlias := 0
		if c.Analysis.ViaAlias {
			viaAlias = 1
		}
		_, err = stmtCard.Exec(
			c.ID, c.OT, c.Alias,
			c.Setcodes[0], c.Setcodes[1], c.Setcodes[2], c.Setcodes[3],
			c.Type, c.ATK, c.DEF, c.Level, c.LScale, c.RScale, c.LinkMarker,
			int64(c.Race), c.Attribute, int64(c.Category),
			c.Name, c.Desc, c.Analysis.ScriptPath, viaAlias, int64(c.RoleMask),
			c.Scores[IdxStarter], c.Scores[IdxExtender], c.Scores[IdxHandTrap],
			c.Scores[IdxNegate], c.Scores[IdxOmniNegate], c.Scores[IdxQuickDisruption],
			c.Scores[IdxBoardBreaker], c.Scores[IdxFloodgate], c.Scores[IdxDrawPower],
			c.Scores[IdxGYResource], c.Scores[IdxBossPayoff], c.Scores[IdxLocksExtraDeck],
			string(procsJSON),
		)
		if err != nil {
			return fmt.Errorf("insert card %d: %w", c.ID, err)
		}

		for ei, ef := range c.Analysis.Effects {
			ir, err := json.Marshal(ef.EffectIR)
			if err != nil {
				return fmt.Errorf("marshal effect %d[%d]: %w", c.ID, ei, err)
			}
			locks := 0
			if ef.LocksExtraDeck {
				locks = 1
			}
			if _, err := stmtEff.Exec(
				c.ID, ei, ef.VarName, ef.ClonedFrom, ef.TypeExpr, ef.CodeExpr, ef.CategoryExpr,
				ef.PropertyExpr, ef.RangeExpr, ef.TargetRange, ef.CountLimit, locks, string(ir),
			); err != nil {
				return fmt.Errorf("insert effect %d[%d]: %w", c.ID, ei, err)
			}
		}

		for _, lid := range c.Analysis.ListedNames {
			if _, err := stmtName.Exec(c.ID, lid); err != nil {
				return err
			}
		}
		for _, sc := range c.Analysis.ListedSeries {
			if _, err := stmtSeries.Exec(c.ID, sc); err != nil {
				return err
			}
		}
	}

	for _, e := range edges {
		if _, err := stmtEdge.Exec(e.SrcID, e.DstID, e.Kind, e.Weight); err != nil {
			return fmt.Errorf("insert edge %d->%d: %w", e.SrcID, e.DstID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("carddb: commit tx: %w", err)
	}
	// Checkpoint and switch to DELETE journal mode so card_index.db is a single self-contained
	// read-only file that unlimited concurrent readers on Windows can open without WAL lock contention.
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode = DELETE;`); err != nil {
		return fmt.Errorf("carddb: finalize output database: %w", err)
	}
	return nil
}

// IndexDB provides fast read-only queries against a built data/card_index.db.
type IndexDB struct {
	db *sql.DB
}

func OpenIndexDB(path string) (*IndexDB, error) {
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=query_only(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("carddb: open index db: %w", err)
	}
	return &IndexDB{db: db}, nil
}

func (idx *IndexDB) Close() error {
	if idx == nil || idx.db == nil {
		return nil
	}
	return idx.db.Close()
}

func visitRows(db *sql.DB, query string, visit func(*sql.Rows) error, args ...any) (err error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := rows.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()
	for rows.Next() {
		if err := visit(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func loadCardDetails(db *sql.DB, cards map[uint32]*CardRecord, cardID *uint32) error {
	where := ""
	var args []any
	if cardID != nil {
		where = " WHERE card_id = ?"
		args = []any{*cardID}
	}

	// Older sidecars only stored Lua setter expressions. Recover those signals
	// locally without opening script paths from another machine's index.
	var hasIR bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('card_effects') WHERE name='effect_ir')`).Scan(&hasIR); err != nil {
		return fmt.Errorf("carddb: inspect effect schema: %w", err)
	}
	irColumn := "NULL"
	if hasIR {
		irColumn = "effect_ir"
	}
	if err := visitRows(db, `SELECT card_id, var_name, cloned_from, type_expr, code_expr, category_expr,
       property_expr, range_expr, target_range, count_limit, locks_extra_deck, `+irColumn+`
FROM card_effects`+where+` ORDER BY card_id, eff_index;`, func(rows *sql.Rows) error {
		var cid uint32
		var ef ParsedEffect
		var locks int
		var ir []byte
		if err := rows.Scan(&cid, &ef.VarName, &ef.ClonedFrom, &ef.TypeExpr, &ef.CodeExpr, &ef.CategoryExpr,
			&ef.PropertyExpr, &ef.RangeExpr, &ef.TargetRange, &ef.CountLimit, &locks, &ir); err != nil {
			return err
		}
		if c := cards[cid]; c != nil {
			ef.LocksExtraDeck = locks != 0
			if !hasIR {
				ef.deriveIR(nil)
				if ef.LocksExtraDeck {
					ef.SummonLockType = "extra"
				}
			} else if err := json.Unmarshal(ir, &ef.EffectIR); err != nil {
				return fmt.Errorf("decode effect IR for card %d: %w", cid, err)
			}
			c.Analysis.Flags |= ef.Flags
			c.Analysis.Effects = append(c.Analysis.Effects, ef)
		}
		return nil
	}, args...); err != nil {
		return fmt.Errorf("carddb: load card effects: %w", err)
	}

	if err := visitRows(db, `SELECT card_id, listed_id FROM card_listed_names`+where+` ORDER BY card_id, listed_id;`, func(rows *sql.Rows) error {
		var cid, lid uint32
		if err := rows.Scan(&cid, &lid); err != nil {
			return err
		}
		if c := cards[cid]; c != nil {
			c.Analysis.ListedNames = append(c.Analysis.ListedNames, lid)
		}
		return nil
	}, args...); err != nil {
		return fmt.Errorf("carddb: load listed names: %w", err)
	}

	if err := visitRows(db, `SELECT card_id, setcode FROM card_listed_series`+where+` ORDER BY card_id, setcode;`, func(rows *sql.Rows) error {
		var cid uint32
		var sc uint16
		if err := rows.Scan(&cid, &sc); err != nil {
			return err
		}
		if c := cards[cid]; c != nil {
			c.Analysis.ListedSeries = append(c.Analysis.ListedSeries, sc)
		}
		return nil
	}, args...); err != nil {
		return fmt.Errorf("carddb: load listed series: %w", err)
	}
	return nil
}

func (idx *IndexDB) GetCard(id uint32) (*CardRecord, error) {
	row := idx.db.QueryRow(`
SELECT id, ot, alias, setcode0, setcode1, setcode2, setcode3,
       type, atk, def, level, lscale, rscale, link_marker, race, attribute, category,
       name, desc, script_path, via_alias, role_mask,
       s_starter, s_extender, s_handtrap, s_negate, s_omninegate, s_quick,
       s_breaker, s_floodgate, s_draw, s_gy, s_boss, s_locks_extra, summon_procs
FROM cards WHERE id = ?;`, id)

	var c CardRecord
	var sc0, sc1, sc2, sc3 uint16
	var race, cat, mask int64
	var viaAlias int
	var procsJSON string
	err := row.Scan(
		&c.ID, &c.OT, &c.Alias, &sc0, &sc1, &sc2, &sc3,
		&c.Type, &c.ATK, &c.DEF, &c.Level, &c.LScale, &c.RScale, &c.LinkMarker,
		&race, &c.Attribute, &cat,
		&c.Name, &c.Desc, &c.Analysis.ScriptPath, &viaAlias, &mask,
		&c.Scores[IdxStarter], &c.Scores[IdxExtender], &c.Scores[IdxHandTrap],
		&c.Scores[IdxNegate], &c.Scores[IdxOmniNegate], &c.Scores[IdxQuickDisruption],
		&c.Scores[IdxBoardBreaker], &c.Scores[IdxFloodgate], &c.Scores[IdxDrawPower],
		&c.Scores[IdxGYResource], &c.Scores[IdxBossPayoff], &c.Scores[IdxLocksExtraDeck],
		&procsJSON,
	)
	if err != nil {
		return nil, err
	}
	c.Setcodes = [4]uint16{sc0, sc1, sc2, sc3}
	c.Race = uint64(race)
	c.Category = uint64(cat)
	c.RoleMask = RoleMask(mask)
	c.Analysis.ViaAlias = viaAlias != 0
	c.Analysis.HasScript = c.Analysis.ScriptPath != ""
	if procsJSON != "" && procsJSON != "null" {
		if err := json.Unmarshal([]byte(procsJSON), &c.Analysis.SummonProcs); err != nil {
			return nil, fmt.Errorf("carddb: decode summon procedures for card %d: %w", id, err)
		}
	}
	if err := loadCardDetails(idx.db, map[uint32]*CardRecord{id: &c}, &id); err != nil {
		return nil, err
	}
	return &c, nil
}

func (idx *IndexDB) SynergyNeighbors(srcID uint32) ([]SynergyEdge, error) {
	rows, err := idx.db.Query(`SELECT src_id, dst_id, kind, weight FROM synergy_edges WHERE src_id = ? ORDER BY weight DESC, dst_id;`, srcID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var edges []SynergyEdge
	for rows.Next() {
		var e SynergyEdge
		if err := rows.Scan(&e.SrcID, &e.DstID, &e.Kind, &e.Weight); err != nil {
			return nil, err
		}
		edges = append(edges, e)
	}
	return edges, rows.Err()
}

// LoadAllCards loads all indexed CardRecords into an in-memory map keyed by card ID.
func (idx *IndexDB) LoadAllCards() (map[uint32]*CardRecord, error) {
	rows, err := idx.db.Query(`
SELECT id, ot, alias, setcode0, setcode1, setcode2, setcode3,
       type, atk, def, level, lscale, rscale, link_marker, race, attribute, category,
       name, desc, script_path, via_alias, role_mask,
       s_starter, s_extender, s_handtrap, s_negate, s_omninegate, s_quick,
       s_breaker, s_floodgate, s_draw, s_gy, s_boss, s_locks_extra, summon_procs
FROM cards;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[uint32]*CardRecord, 16000)
	for rows.Next() {
		c := new(CardRecord)
		var sc0, sc1, sc2, sc3 uint16
		var race, cat, mask int64
		var viaAlias int
		var procsJSON string
		if err := rows.Scan(
			&c.ID, &c.OT, &c.Alias, &sc0, &sc1, &sc2, &sc3,
			&c.Type, &c.ATK, &c.DEF, &c.Level, &c.LScale, &c.RScale, &c.LinkMarker,
			&race, &c.Attribute, &cat,
			&c.Name, &c.Desc, &c.Analysis.ScriptPath, &viaAlias, &mask,
			&c.Scores[IdxStarter], &c.Scores[IdxExtender], &c.Scores[IdxHandTrap],
			&c.Scores[IdxNegate], &c.Scores[IdxOmniNegate], &c.Scores[IdxQuickDisruption],
			&c.Scores[IdxBoardBreaker], &c.Scores[IdxFloodgate], &c.Scores[IdxDrawPower],
			&c.Scores[IdxGYResource], &c.Scores[IdxBossPayoff], &c.Scores[IdxLocksExtraDeck],
			&procsJSON,
		); err != nil {
			return nil, err
		}
		c.Setcodes = [4]uint16{sc0, sc1, sc2, sc3}
		c.Race = uint64(race)
		c.Category = uint64(cat)
		c.RoleMask = RoleMask(mask)
		c.Analysis.ViaAlias = viaAlias != 0
		c.Analysis.HasScript = c.Analysis.ScriptPath != ""
		if procsJSON != "" && procsJSON != "null" {
			if err := json.Unmarshal([]byte(procsJSON), &c.Analysis.SummonProcs); err != nil {
				return nil, fmt.Errorf("carddb: decode summon procedures for card %d: %w", c.ID, err)
			}
		}
		out[c.ID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := loadCardDetails(idx.db, out, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// LoadSynergyAdj loads directed synergy adjacency lists (srcID -> dstID -> weight).
func (idx *IndexDB) LoadSynergyAdj() (map[uint32]map[uint32]float64, error) {
	rows, err := idx.db.Query(`SELECT src_id, dst_id, MAX(weight) FROM synergy_edges GROUP BY src_id, dst_id;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	adj := make(map[uint32]map[uint32]float64, 8192)
	for rows.Next() {
		var src, dst uint32
		var w float64
		if err := rows.Scan(&src, &dst, &w); err != nil {
			return nil, err
		}
		m := adj[src]
		if m == nil {
			m = make(map[uint32]float64)
			adj[src] = m
		}
		m[dst] = w
	}
	return adj, rows.Err()
}
