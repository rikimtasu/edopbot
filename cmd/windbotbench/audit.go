package main

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"edopbot/internal/deckbuilder"
	"edopbot/internal/protocol"
	"edopbot/internal/replay"
)

// Cross-check the release against the actual case-sensitive C# registrations.
// A test registration without a playable deck is not an opponent.
func sourceRoster(source, decksDir string) (map[string]*deckbuilder.Deck, error) {
	paths, err := filepath.Glob(filepath.Join(source, "Game", "AI", "Decks", "*.cs"))
	if err != nil {
		return nil, err
	}
	release, err := windbotRoster(decksDir)
	if err != nil {
		return nil, err
	}
	reg := regexp.MustCompile(`\[Deck\("([^"]+)",\s*"([^"]+)"(?:,\s*"([^"]+)")?\)\]`)
	roster := make(map[string]*deckbuilder.Deck)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		for _, m := range reg.FindAllStringSubmatch(string(data), -1) {
			name, filename := m[1], m[2]+".ydk"
			original, err := os.ReadFile(filepath.Join(source, "Decks", filename))
			if m[3] == "Test" && os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if roster[name] != nil || filepath.Base(release[name]) != filename {
				return nil, fmt.Errorf("missing, duplicate or mismatched release deck for %q (%s)", name, filename)
			}
			actual, err := os.ReadFile(release[name])
			if err != nil {
				return nil, err
			}
			if !bytes.Equal(bytes.ReplaceAll(actual, []byte("\r\n"), []byte("\n")), bytes.ReplaceAll(original, []byte("\r\n"), []byte("\n"))) {
				return nil, fmt.Errorf("%s differs from source", filename)
			}
			roster[name], err = deckbuilder.ParseYDK(bytes.NewReader(original))
			if err != nil {
				return nil, err
			}
		}
	}
	if len(roster) != len(release) {
		return nil, fmt.Errorf("found %d source opponents and %d release decks", len(roster), len(release))
	}
	return roster, nil
}

type replayResult struct {
	tag, reason string
	turns       int
	lp          [2]int
}

// Verify the exact opening draws, then reconstruct the outcome from core
// packets independently of the live board tracker and the per-game CSV.
func auditReplay(raw []byte, seed [4]uint64, seat int, decks [2]*deckbuilder.Deck) (replayResult, error) {
	var r replayResult
	le := binary.LittleEndian
	const header = 72
	const start = header + 96 // two names with counts, then 64-bit duel flags
	if len(raw) < start || !bytes.Equal(raw[:4], []byte("yrpX")) || int(le.Uint32(raw[16:])) != len(raw)-header ||
		le.Uint32(raw[72:]) != 1 || le.Uint32(raw[116:]) != 1 || le.Uint64(raw[160:]) != protocol.DuelModeMR5 {
		return r, fmt.Errorf("unexpected replay header or size")
	}
	for i, word := range seed {
		if le.Uint64(raw[40+8*i:]) != word {
			return r, fmt.Errorf("seed mismatch")
		}
	}
	for p, offset := range []int{76, 120} {
		name := "WindBot"
		if p == seat {
			name = "EDOPBot"
		}
		if !bytes.Equal(raw[offset:offset+40], writeUTF16Fixed(name, 20)) {
			return r, fmt.Errorf("wrong player in seat %d", p)
		}
	}
	packets, _, err := replay.ReadYRPXPackets(raw)
	if err != nil {
		return r, err
	}
	if len(packets) < 3 || packets[0].Message != protocol.MsgStart || len(packets[0].Body) != 17 {
		return r, fmt.Errorf("missing start packet")
	}
	for p, d := range decks {
		b := packets[0].Body
		r.lp[p] = int(le.Uint32(b[1+4*p:]))
		if r.lp[p] != 8000 || int(le.Uint16(b[9+4*p:])) != len(d.Main) || int(le.Uint16(b[11+4*p:])) != len(d.Extra) {
			return r, fmt.Errorf("wrong starting LP or deck sizes for seat %d", p)
		}
	}
	r.tag = "ERROR"
	var drew [2]bool
	size := start
	for i, packet := range packets {
		b := packet.Body
		size += 5 + len(b)
		switch packet.Message {
		case protocol.MsgStart:
			if i != 0 {
				return r, fmt.Errorf("multiple starts")
			}
		case protocol.MsgDraw:
			if r.turns > 0 {
				continue
			}
			if len(b) != 45 || b[0] > 1 || drew[b[0]] || le.Uint32(b[1:]) != 5 {
				return r, fmt.Errorf("invalid opening draw")
			}
			p := b[0]
			drew[p] = true
			deck := deckbuilder.ShuffledMain(decks[p].Main, seed[2*p], seed[2*p+1])
			for j := range 5 {
				if len(deck) <= j || le.Uint32(b[5+8*j:]) != deck[j] {
					return r, fmt.Errorf("wrong opening card %d for seat %d", j+1, p)
				}
			}
		case protocol.MsgNewTurn:
			if len(b) != 1 || b[0] > 1 || r.turns == 0 && b[0] != 0 {
				return r, fmt.Errorf("invalid starting player or turn packet")
			}
			r.turns++
		case protocol.MsgDamage, protocol.MsgPayLPCost, protocol.MsgRecover, protocol.MsgLPUpdate:
			if len(b) != 5 || b[0] > 1 {
				return r, fmt.Errorf("invalid LP packet")
			}
			p, value := b[0], int(le.Uint32(b[1:]))
			switch packet.Message {
			case protocol.MsgRecover:
				r.lp[p] += value
			case protocol.MsgLPUpdate:
				r.lp[p] = value
			default:
				r.lp[p] = max(0, r.lp[p]-value)
			}
		case protocol.MsgWin:
			if len(b) != 2 || b[0] > 2 {
				return r, fmt.Errorf("invalid winner")
			}
			tag := "WindBot"
			if int(b[0]) == seat {
				tag = "EDOPBot"
			} else if b[0] == 2 {
				tag = "DRAW"
			}
			// Several core paths repeat MSG_WIN in a final batch.
			reason := strconv.Itoa(int(b[1]))
			if r.reason != "" && (r.tag != tag || r.reason != reason) {
				return r, fmt.Errorf("conflicting wins")
			}
			r.tag, r.reason = tag, reason
		case protocol.MsgRetry:
			return r, fmt.Errorf("rejected action in replay")
		}
	}
	if size != len(raw) || !drew[0] || !drew[1] || r.turns == 0 {
		return r, fmt.Errorf("missing cards, turns or truncated packets")
	}
	if r.reason == "1" && r.lp[0] != 0 && r.lp[1] != 0 {
		return r, fmt.Errorf("LP victory with both players alive")
	}
	return r, nil
}

type score struct {
	wins, losses, draws, errors int
}

func (s *score) count(tag string) {
	switch tag {
	case "EDOPBot":
		s.wins++
	case "WindBot":
		s.losses++
	case "DRAW":
		s.draws++
	default:
		s.errors++
	}
}

func auditRun(source, decksDir, edopPath, csvPath, replayDir, summaryPath string, base uint64, games int) error {
	roster, err := sourceRoster(source, decksDir)
	if err != nil {
		return err
	}
	var fixed *deckbuilder.Deck
	if edopPath != "" {
		fixed, err = deckbuilder.LoadYDK(edopPath)
		if err != nil {
			return err
		}
	}
	f, err := os.Open(csvPath)
	if err != nil {
		return err
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return err
	}
	if len(rows) != 1+games*len(roster) || strings.Join(rows[0], ",") != "executor,game,seed,seat,result,turns,lp0,lp1,decisions,win_reason,error" {
		return fmt.Errorf("expected header and %d games, got %d rows", games*len(roster), len(rows))
	}
	seen := make(map[string]bool)
	scores := make(map[string]*[2]score)
	var total score
	str := strconv.Itoa
	for _, row := range rows[1:] {
		name := row[0]
		g, err := strconv.Atoi(row[1])
		seat := (g - 1) % 2
		path := gamePath(replayDir, name, g, "yrpX")
		if err != nil || g < 1 || g > games || roster[name] == nil || seen[path] || row[2] != strconv.FormatUint(base, 10) || row[3] != str(seat) {
			return fmt.Errorf("unexpected or duplicate game %v", row)
		}
		seen[path] = true
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		decks := [2]*deckbuilder.Deck{roster[name], roster[name]}
		if fixed != nil {
			decks[seat] = fixed
		}
		r, err := auditReplay(raw, duelSeed(base, name, uint64((g+1)/2)), seat, decks)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if row[4] != r.tag || row[5] != str(r.turns) || row[6] != str(r.lp[0]) || row[7] != str(r.lp[1]) || row[9] != r.reason || (row[10] != "") != (r.tag == "ERROR") {
			return fmt.Errorf("%s: replay %+v disagrees with %v", path, r, row)
		}
		if scores[name] == nil {
			scores[name] = new([2]score)
		}
		scores[name][seat].count(r.tag)
		total.count(r.tag)
	}
	summary := [][]string{{"executor", "first_wins", "first_losses", "first_draws", "first_incomplete", "second_wins", "second_losses", "second_draws", "second_incomplete"}}
	won, both, ahead := 0, 0, 0
	for _, name := range slices.Sorted(maps.Keys(roster)) {
		s := scores[name]
		if s[0].wins+s[1].wins > 0 {
			won++
		}
		if s[0].wins*s[1].wins > 0 {
			both++
		}
		if s[0].wins+s[1].wins > s[0].losses+s[1].losses {
			ahead++
		}
		row := []string{name}
		for _, seat := range s {
			row = append(row, str(seat.wins), str(seat.losses), str(seat.draws), str(seat.errors))
		}
		summary = append(summary, row)
	}
	out, err := os.Create(summaryPath)
	if err != nil {
		return err
	}
	err = csv.NewWriter(out).WriteAll(summary)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		fmt.Printf("Verified %d replays: %d wins, %d losses, %d draws, %d incomplete. Won against %d/%d, from both seats %d, ahead on wins %d.\n", len(seen), total.wins, total.losses, total.draws, total.errors, won, len(roster), both, ahead)
	}
	return err
}
