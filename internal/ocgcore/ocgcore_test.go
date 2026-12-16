package ocgcore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"edopbot/internal/protocol"
)

func testPaths(t *testing.T) (string, string) {
	t.Helper()
	cdb := filepath.Join("..", "..", "data", "cards.cdb")
	scripts := filepath.Join("..", "..", "third_party", "scripts")
	return cdb, scripts
}

func loadDeclarableCards(t *testing.T, cdbPath string) []protocol.DeclarableCard {
	t.Helper()
	db, err := sql.Open("sqlite", cdbPath+"?mode=ro")
	if err != nil {
		t.Fatalf("open cards.cdb: %v", err)
	}
	defer db.Close()

	rows, err := db.Query("SELECT id, alias, setcode, type, attribute, race FROM datas")
	if err != nil {
		t.Fatalf("query datas: %v", err)
	}
	defer rows.Close()

	var cards []protocol.DeclarableCard
	for rows.Next() {
		var id, alias, typ, attr uint32
		var rawSC, race uint64
		if err := rows.Scan(&id, &alias, &rawSC, &typ, &attr, &race); err != nil {
			t.Fatalf("scan datas: %v", err)
		}
		var sc [4]uint16
		for i := 0; i < 4; i++ {
			sc[i] = uint16((rawSC >> (16 * i)) & 0xffff)
		}
		cards = append(cards, protocol.DeclarableCard{
			Code:      id,
			Alias:     alias,
			Setcodes:  sc,
			Type:      typ,
			Attribute: attr,
			Race:      race,
		})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows err: %v", err)
	}
	return cards
}

func sampleDecks(rng *rand.Rand) (main [2][]uint32, extra [2][]uint32) {
	baseMain := []uint32{
		423705, 423705, // Gearfried the Iron Knight (Lv4 Warrior)
		1362589, 1362589, // Photon Crusher (Lv4 Warrior 2000 ATK)
		1557341, 1557341, // Rose, Warrior of Revenge (Lv4 Warrior Tuner)
		63977008, 63977008, // Junk Synchron (Lv3 Warrior Tuner)
		70095154, 70095154, // Cyber Dragon
		14558127, 14558127, // Ash Blossom & Joyous Spring
		97268402, 97268402, // Effect Veiler
		59438930, 59438930, // Ghost Ogre & Snow Rabbit
		32807846, 32807846, // Reinforcement of the Army
		83764718,           // Monster Reborn
		12580477,           // Raigeki
		18144506,           // Harpie's Feather Duster
		53129443, 53129443, // Dark Hole
		55144522,           // Pot of Greed
		70368879, 70368879, // Upstart Goblin
		35261759, 35261759, // Pot of Desires
		81439173,           // Foolish Burial
		8267140, 8267140,   // Cosmic Cyclone
		10045474, 10045474, // Infinite Impermanence
		82732705, 82732705, // Skill Drain
		41420027, 41420027, // Solemn Judgment
		44095762,           // Mirror Force
		53582587,           // Torrential Tribute
		94192409, 94192409, // Compulsory Evacuation Device
	}
	baseExtra := []uint32{
		84013237, // Number 39: Utopia
		46772449, // Evilswarm Exciton Knight
		73580471, // Black Rose Dragon
		44508094, // Stardust Dragon
		84815190, // Baronne de Fleur
		65741786, // I:P Masquerena
		38342335, // Knightmare Unicorn
		86066372, // Accesscode Talker
		5043010,  // Firewall Dragon
	}
	for p := 0; p < 2; p++ {
		m := make([]uint32, len(baseMain))
		copy(m, baseMain)
		rng.Shuffle(len(m), func(i, j int) { m[i], m[j] = m[j], m[i] })
		main[p] = m
		e := make([]uint32, len(baseExtra))
		copy(e, baseExtra)
		extra[p] = e
	}
	return main, extra
}

type duelOutcome struct {
	winner    uint8
	winReason uint8
	steps     int
	actions   [][]byte
}

func runRandomDuel(ctx context.Context, env *Env, decl []protocol.DeclarableCard, seedVal uint64) (duelOutcome, error) {
	rng := rand.New(rand.NewSource(int64(seedVal)))
	main, extra := sampleDecks(rng)
	cfg := DuelConfig{
		Seed:      [4]uint64{seedVal ^ 0x1111, seedVal ^ 0x2222, seedVal ^ 0x3333, seedVal ^ 0x4444},
		Flags:     protocol.DuelModeMR5,
		LP:        [2]uint32{8000, 8000},
		StartHand: [2]uint32{5, 5},
		DrawCount: [2]uint32{1, 1},
		MainDeck:  main,
		ExtraDeck: extra,
	}

	duel, err := env.NewDuel(cfg)
	if err != nil {
		return duelOutcome{}, err
	}
	defer duel.Close()

	res, err := duel.Step()
	if err != nil {
		return duelOutcome{}, err
	}

	const maxDecisions = 600
	var out duelOutcome
	for out.steps < maxDecisions {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if res.Status == StatusRetry {
			return out, fmt.Errorf("unexpected StatusRetry on step %d (last msg %d)", out.steps, res.LastMsgType)
		}
		if res.Status == StatusError {
			return out, fmt.Errorf("unexpected StatusError on step %d (last msg %d)", out.steps, res.LastMsgType)
		}
		if res.Status == StatusEnd {
			out.winner = res.Winner
			out.winReason = res.WinReason
			return out, nil
		}
		if res.Status != StatusAwaiting {
			return out, fmt.Errorf("unexpected status %d", res.Status)
		}

		frames, err := protocol.SplitCoreBatch(res.Messages)
		if err != nil {
			return out, fmt.Errorf("SplitCoreBatch: %w", err)
		}
		var promptFrame *protocol.RawMsg
		for i := len(frames) - 1; i >= 0; i-- {
			if protocol.IsPromptMsgType(frames[i].Type) {
				promptFrame = &frames[i]
				break
			}
		}
		if promptFrame == nil {
			return out, fmt.Errorf("no prompt frame found in batch of %d frames", len(frames))
		}
		prompt, err := protocol.ParsePrompt(*promptFrame)
		if err != nil {
			return out, fmt.Errorf("ParsePrompt(type=%d): %w", promptFrame.Type, err)
		}
		resps, err := protocol.LegalResponses(prompt, decl)
		if err != nil {
			return out, fmt.Errorf("LegalResponses(type=%d): %w", promptFrame.Type, err)
		}
		choice := resps[rng.Intn(len(resps))]
		out.actions = append(out.actions, choice)

		if err := duel.Respond(choice); err != nil {
			return out, fmt.Errorf("Respond: %w", err)
		}
		out.steps++
		res, err = duel.Step()
		if err != nil {
			return out, fmt.Errorf("Step: %w", err)
		}
	}
	return out, nil
}

func TestEnvAndDuelLifecycle(t *testing.T) {
	cdb, scripts := testPaths(t)
	env, err := NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()

	if cnt := env.CardCount(); cnt < 13000 {
		t.Fatalf("expected > 13000 cards, got %d", cnt)
	}
}

func TestHeadlessRandomVsRandomDuels(t *testing.T) {
	cdb, scripts := testPaths(t)
	decl := loadDeclarableCards(t, cdb)
	env, err := NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()

	pool, err := NewWorkerPool(env, 0)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	const numDuels = 32
	outcomes := make([]duelOutcome, numDuels)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	err = pool.RunParallel(ctx, numDuels, func(jCtx context.Context, e *Env, idx int) error {
		out, err := runRandomDuel(jCtx, e, decl, uint64(idx+101))
		if err != nil {
			return fmt.Errorf("duel %d: %w", idx, err)
		}
		outcomes[idx] = out
		return nil
	})
	if err != nil {
		t.Fatalf("RunParallel random-vs-random failed: %v", err)
	}

	ended := 0
	for i, o := range outcomes {
		if o.winner != 0xff {
			ended++
		}
		if len(o.actions) == 0 {
			t.Fatalf("duel %d produced zero actions", i)
		}
	}
	if ended == 0 {
		t.Fatalf("expected at least some duels to reach MSG_WIN within 600 steps, got 0/%d", numDuels)
	}
	t.Logf("Completed %d parallel random-vs-random duels (%d reached MSG_WIN within 600 decisions)", numDuels, ended)
}

func TestDeterministicReplay(t *testing.T) {
	cdb, scripts := testPaths(t)
	decl := loadDeclarableCards(t, cdb)
	env, err := NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()

	pool, err := NewWorkerPool(env, 1)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	err = pool.Submit(context.Background(), func(ctx context.Context, e *Env) error {
		const seedVal uint64 = 777777
		out, err := runRandomDuel(ctx, e, decl, seedVal)
		if err != nil {
			return fmt.Errorf("initial run: %w", err)
		}
		if len(out.actions) < 6 {
			return fmt.Errorf("too few actions recorded: %d", len(out.actions))
		}
		prefixLen := len(out.actions) / 2

		buildCfg := func() DuelConfig {
			rng := rand.New(rand.NewSource(int64(seedVal)))
			main, extra := sampleDecks(rng)
			return DuelConfig{
				Seed:      [4]uint64{seedVal ^ 0x1111, seedVal ^ 0x2222, seedVal ^ 0x3333, seedVal ^ 0x4444},
				Flags:     protocol.DuelModeMR5,
				LP:        [2]uint32{8000, 8000},
				StartHand: [2]uint32{5, 5},
				DrawCount: [2]uint32{1, 1},
				MainDeck:  main,
				ExtraDeck: extra,
			}
		}

		d1, err := e.NewDuel(buildCfg())
		if err != nil {
			return err
		}
		defer d1.Close()

		res1, err := d1.Step()
		if err != nil {
			return err
		}
		for i := 0; i < prefixLen; i++ {
			if err := d1.Respond(out.actions[i]); err != nil {
				return err
			}
			res1, err = d1.Step()
			if err != nil {
				return err
			}
		}

		d2, err := e.NewDuel(buildCfg())
		if err != nil {
			return err
		}
		defer d2.Close()

		res2, err := d2.Replay(out.actions[:prefixLen])
		if err != nil {
			return err
		}

		if res1.Status != res2.Status || res1.AwaitingPlayer != res2.AwaitingPlayer || res1.LastMsgType != res2.LastMsgType {
			return fmt.Errorf("step result metadata mismatch: %+v vs %+v", res1, res2)
		}
		if !bytes.Equal(res1.Messages, res2.Messages) {
			return fmt.Errorf("replayed final messages differ (%d vs %d bytes)", len(res1.Messages), len(res2.Messages))
		}

		qFlags := protocol.QueryCode | protocol.QueryPosition | protocol.QueryAttack | protocol.QueryDefense
		for p := uint8(0); p < 2; p++ {
			for _, loc := range []uint32{protocol.LocationHand, protocol.LocationMZone, protocol.LocationSZone, protocol.LocationGrave} {
				q1, err := d1.QueryLocation(p, loc, qFlags)
				if err != nil {
					return err
				}
				q2, err := d2.QueryLocation(p, loc, qFlags)
				if err != nil {
					return err
				}
				if len(q1) != len(q2) {
					return fmt.Errorf("p%d loc %d count mismatch: %d vs %d", p, loc, len(q1), len(q2))
				}
				for idx := range q1 {
					if q1[idx].Empty != q2[idx].Empty || q1[idx].Code != q2[idx].Code || q1[idx].Position != q2[idx].Position {
						return fmt.Errorf("p%d loc %d slot %d mismatch: %+v vs %+v", p, loc, idx, q1[idx], q2[idx])
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("TestDeterministicReplay failed: %v", err)
	}
}

func TestPoolContextCancellation(t *testing.T) {
	cdb, scripts := testPaths(t)
	env, err := NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()

	pool, err := NewWorkerPool(env, 2)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = pool.Submit(ctx, func(ctx context.Context, env *Env) error {
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestNewDuelFromStateMidGame(t *testing.T) {
	cdb, scripts := testPaths(t)
	env, err := NewEnv(cdb, scripts)
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Close()

	pool, err := NewWorkerPool(env, 1)
	if err != nil {
		t.Fatalf("NewWorkerPool: %v", err)
	}
	defer pool.Close()

	err = pool.Submit(context.Background(), func(ctx context.Context, e *Env) error {
		cfg := StateConfig{
			Seed:       [4]uint64{101, 202, 303, 404},
			Flags:      protocol.DuelModeMR5 | protocol.DuelAttackFirstTurn,
			LP:         [2]uint32{4500, 6000},
			TurnPlayer: 0,
			Cards: []PlacedCard{
				// Seat 0 MZone[0]: Photon Crusher (2000 ATK)
				{Code: 1362589, Owner: 0, Con: 0, Loc: protocol.LocationMZone, Seq: 0, Pos: protocol.PosFaceUpAttack},
				// Seat 1 MZone[1]: Gearfried the Iron Knight (1800 ATK)
				{Code: 423705, Owner: 1, Con: 1, Loc: protocol.LocationMZone, Seq: 1, Pos: protocol.PosFaceUpAttack},
				// Seat 0 Hand: Pot of Greed, ROTA, Monster Reborn
				{Code: 55144522, Owner: 0, Con: 0, Loc: protocol.LocationHand, Seq: 0, Pos: protocol.PosFaceDown},
				{Code: 32807846, Owner: 0, Con: 0, Loc: protocol.LocationHand, Seq: 1, Pos: protocol.PosFaceDown},
				{Code: 83764718, Owner: 0, Con: 0, Loc: protocol.LocationHand, Seq: 2, Pos: protocol.PosFaceDown},
				// Seat 0 GY: Gearfried the Iron Knight
				{Code: 423705, Owner: 0, Con: 0, Loc: protocol.LocationGrave, Seq: 0, Pos: protocol.PosFaceUp},
				// Seat 0 Deck (index 0 = top of deck -> 1362589, then 423705)
				{Code: 1362589, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
				{Code: 423705, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
				{Code: 1362589, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
				{Code: 423705, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
				// Seat 1 Deck
				{Code: 423705, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
				{Code: 1362589, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
				{Code: 423705, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense},
			},
		}

		duel, err := e.NewDuelFromState(cfg)
		if err != nil {
			return fmt.Errorf("NewDuelFromState: %w", err)
		}
		defer duel.Close()

		res, err := duel.Step()
		if err != nil {
			return fmt.Errorf("Step: %w", err)
		}
		if res.Status != StatusAwaiting || res.LastMsgType != protocol.MsgSelectIdleCmd {
			return fmt.Errorf("expected StatusAwaiting + MsgSelectIdleCmd, got status=%d lastMsg=%d", res.Status, res.LastMsgType)
		}

		frames, err := protocol.SplitCoreBatch(res.Messages)
		if err != nil {
			return err
		}
		var idle *protocol.SelectIdleCmdPrompt
		for i := len(frames) - 1; i >= 0; i-- {
			if frames[i].Type == protocol.MsgSelectIdleCmd {
				pr, err := protocol.ParsePrompt(frames[i])
				if err != nil {
					return err
				}
				idle = pr.(*protocol.SelectIdleCmdPrompt)
				break
			}
		}
		if idle == nil {
			return errors.New("SelectIdleCmdPrompt not found")
		}
		if !idle.CanBP {
			return errors.New("expected legal Battle Phase with DUEL_ATTACK_FIRST_TURN")
		}

		// Verify Pot of Greed (55144522), ROTA (32807846), and Monster Reborn (83764718) are all activatable.
		seenAct := make(map[uint32]int)
		for i, a := range idle.Activatables {
			seenAct[a.Code] = i
		}
		for _, want := range []uint32{55144522, 32807846, 83764718} {
			if _, ok := seenAct[want]; !ok {
				return fmt.Errorf("expected card %d in Activatables, got %+v", want, idle.Activatables)
			}
		}

		// Verify reconstructed LP and zones via queries.
		fieldBuf, err := duel.QueryField()
		if err != nil || len(fieldBuf) < 8 {
			return fmt.Errorf("QueryField failed: len=%d err=%v", len(fieldBuf), err)
		}
		lp0 := binary.LittleEndian.Uint32(fieldBuf[4:8])
		if lp0 != 4500 {
			return fmt.Errorf("expected Seat 0 LP 4500, got %d", lp0)
		}

		qFlags := protocol.QueryCode | protocol.QueryPosition
		hand0, err := duel.QueryLocation(0, protocol.LocationHand, qFlags)
		if err != nil || len(hand0) != 3 {
			return fmt.Errorf("expected 3 cards in Seat 0 hand, got %d (err=%v)", len(hand0), err)
		}
		mz0, err := duel.QueryLocation(0, protocol.LocationMZone, qFlags)
		if err != nil || len(mz0) == 0 || mz0[0].Empty || mz0[0].Code != 1362589 {
			return fmt.Errorf("expected Photon Crusher in Seat 0 MZone[0], got %+v (err=%v)", mz0, err)
		}
		mz1, err := duel.QueryLocation(1, protocol.LocationMZone, qFlags)
		if err != nil || len(mz1) < 2 || mz1[1].Empty || mz1[1].Code != 423705 {
			return fmt.Errorf("expected Gearfried in Seat 1 MZone[1], got %+v (err=%v)", mz1, err)
		}
		gy0, err := duel.QueryLocation(0, protocol.LocationGrave, qFlags)
		if err != nil || len(gy0) != 1 || gy0[0].Code != 423705 {
			return fmt.Errorf("expected Gearfried in Seat 0 GY, got %+v (err=%v)", gy0, err)
		}

		// Activate Pot of Greed and verify clean step + top-of-deck draw order (no StatusRetry).
		if err := duel.Respond(protocol.EncodeCmdResponse(5, uint16(seenAct[55144522]))); err != nil {
			return err
		}
		res2, err := duel.Step()
		if err != nil {
			return err
		}
		if res2.Status == StatusRetry || res2.Status == StatusError {
			return fmt.Errorf("unexpected status after Pot of Greed: %d", res2.Status)
		}
		// Advance past any SelectPlace/SelectChain prompt until Pot of Greed resolves back to SelectIdleCmd.
		for step := 0; step < 4 && res2.Status == StatusAwaiting && res2.LastMsgType != protocol.MsgSelectIdleCmd; step++ {
			frames2, err := protocol.SplitCoreBatch(res2.Messages)
			if err != nil {
				return err
			}
			var nextPr protocol.Prompt
			for i := len(frames2) - 1; i >= 0; i-- {
				if protocol.IsPromptMsgType(frames2[i].Type) {
					nextPr, err = protocol.ParsePrompt(frames2[i])
					if err != nil {
						return err
					}
					break
				}
			}
			if nextPr == nil {
				break
			}
			resps, err := protocol.LegalResponses(nextPr, nil)
			if err != nil || len(resps) == 0 {
				return fmt.Errorf("LegalResponses(%d): %v", nextPr.MsgType(), err)
			}
			if err := duel.Respond(resps[0]); err != nil {
				return err
			}
			res2, err = duel.Step()
			if err != nil || res2.Status == StatusRetry || res2.Status == StatusError {
				return fmt.Errorf("step %d after Pot of Greed failed: status=%d lastMsg=%d err=%v", step, res2.Status, res2.LastMsgType, err)
			}
		}
		handAfter, err := duel.QueryLocation(0, protocol.LocationHand, qFlags)
		if err != nil || len(handAfter) != 4 {
			return fmt.Errorf("expected 4 cards in hand after Pot of Greed (status=%d lastMsg=%d), got %d (err=%v)", res2.Status, res2.LastMsgType, len(handAfter), err)
		}
		if handAfter[2].Code != 1362589 || handAfter[3].Code != 423705 {
			return fmt.Errorf("expected top-of-deck draw order [1362589, 423705], got [%d, %d]", handAfter[2].Code, handAfter[3].Code)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("TestNewDuelFromStateMidGame failed: %v", err)
	}
}
