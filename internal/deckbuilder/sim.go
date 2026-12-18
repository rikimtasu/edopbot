package deckbuilder

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"edopbot/internal/carddb"
	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/search"
	"edopbot/internal/state"
)

// Turn1Config controls headless Turn-1 test-hand simulations.
type Turn1Config struct {
	Hands           int
	Seed            uint64
	MaxDecisions    int
	OppHandTrapRate float64 // Probability [0..1] that the passive opponent opens 1-2 standard hand traps (0 = pure goldfish)
}

// DeadCardStat reports how often a card remained unused in hand at the end of Turn 1.
type DeadCardStat struct {
	Code      uint32  `json:"code"`
	Name      string  `json:"name"`
	DeadHands int     `json:"dead_hands"`
	DeadRate  float64 `json:"dead_rate"`
	IsBrick   bool    `json:"is_brick"`
}

// HandSample summarizes one simulated opening 5-card Turn-1 test hand.
type HandSample struct {
	HandCodes       []uint32 `json:"hand_codes"`
	HandNames       []string `json:"hand_names"`
	DeadHandCodes   []uint32 `json:"dead_hand_codes,omitempty"`
	ActionsTaken    int      `json:"actions_taken"`
	EndMonsters     int      `json:"end_monsters"`
	EndBackrow      int      `json:"end_backrow"`
	Disruptions     int      `json:"disruptions"`
	Bosses          int      `json:"bosses"`
	EndBoardScore   float64  `json:"end_board_score"`
	Playable        bool     `json:"playable"`
	OppDisrupted    bool     `json:"opp_disrupted,omitempty"`
	PlayedThroughHT bool     `json:"played_through_ht,omitempty"`
}

// Turn1Report aggregates headless Turn-1 simulation statistics across N hands.
type Turn1Report struct {
	HandsSimulated    int            `json:"hands_simulated"`
	PlayableRate      float64        `json:"playable_rate"`
	AvgBoardScore     float64        `json:"avg_board_score"`
	AvgMonsters       float64        `json:"avg_monsters"`
	AvgBackrow        float64        `json:"avg_backrow"`
	AvgDisruptions    float64        `json:"avg_disruptions"`
	AvgBossSummons    float64        `json:"avg_boss_summons"`
	AvgDeadCards      float64        `json:"avg_dead_cards"`
	OppHandTrapRate   float64        `json:"opp_handtrap_rate,omitempty"`
	HandsDisrupted    int            `json:"hands_disrupted,omitempty"`
	PlayThroughHTRate float64        `json:"play_through_ht_rate,omitempty"`
	TopDeadCards      []DeadCardStat `json:"top_dead_cards,omitempty"`
	SampleHands       []HandSample   `json:"sample_hands"`
}

func isBrickCard(cd *carddb.CardRecord) bool {
	if cd == nil {
		return true
	}
	isStarter := cd.RoleMask.Has(carddb.RoleStarter)
	isDraw := cd.RoleMask.Has(carddb.RoleDrawPower)
	isHT := cd.RoleMask.Has(carddb.RoleHandTrap)
	isLowMonster := (cd.Type&protocol.TypeMonster) != 0 &&
		(cd.Type&(protocol.TypeRitual|protocol.TypeSpSummon)) == 0 &&
		cd.Level <= 4 && !isHT
	if isStarter || isDraw || isLowMonster {
		return false
	}
	return !isHT &&
		!cd.RoleMask.Has(carddb.RoleBoardBreaker) &&
		!cd.RoleMask.Has(carddb.RoleExtender) &&
		!cd.RoleMask.Has(carddb.RoleFloodgate) &&
		!cd.RoleMask.Has(carddb.RoleQuickDisruption)
}

// SimulateTurn1 runs N seeded Turn-1 solo test hands in parallel via ocgcore.WorkerPool.
func SimulateTurn1(ctx context.Context, d *Deck, pool *ocgcore.WorkerPool, lookup *search.CardLookup, cfg Turn1Config) (Turn1Report, error) {
	if cfg.Hands <= 0 {
		cfg.Hands = 64
	}
	if cfg.MaxDecisions <= 0 {
		cfg.MaxDecisions = 45
	}
	if cfg.Seed == 0 {
		cfg.Seed = 0x1337c0de
	}

	oppHTRate := cfg.OppHandTrapRate
	if oppHTRate < 0 {
		oppHTRate = 0
	}
	if oppHTRate > 1 {
		oppHTRate = 1
	}

	// Passive vanilla opponent deck so Turn-1 combos resolve without opponent chain delays.
	oppDeck := make([]uint32, 40)
	for i := range oppDeck {
		oppDeck[i] = 89631139 // Blue-Eyes White Dragon (vanilla Lv8, zero Turn-0 handtraps)
	}
	// Disruption-enabled opponent deck: opens Ash Blossom (14558127) + Infinite Impermanence (10045474) in top 5.
	oppHTDeck := make([]uint32, 40)
	copy(oppHTDeck, oppDeck)
	oppHTDeck[0] = 14558127 // Ash Blossom & Joyous Spring
	oppHTDeck[1] = 10045474 // Infinite Impermanence

	var decl []protocol.DeclarableCard
	if lookup != nil {
		decl = lookup.Declarable
	}

	results := make([]HandSample, cfg.Hands)
	var mu sync.Mutex
	completed := 0

	err := pool.RunParallel(ctx, cfg.Hands, func(jCtx context.Context, env *ocgcore.Env, idx int) error {
		seedVal := cfg.Seed + uint64(idx+1)*0x9e3779b97f4a7c15
		rng := rand.New(rand.NewSource(int64(seedVal)))

		mainCopy := make([]uint32, len(d.Main))
		copy(mainCopy, d.Main)
		rng.Shuffle(len(mainCopy), func(i, j int) { mainCopy[i], mainCopy[j] = mainCopy[j], mainCopy[i] })

		sample := HandSample{}
		handN := 5
		if len(mainCopy) < handN {
			handN = len(mainCopy)
		}
		sample.HandCodes = append([]uint32(nil), mainCopy[:handN]...)
		for _, c := range sample.HandCodes {
			if cd := lookup.Get(c); cd != nil {
				sample.HandNames = append(sample.HandNames, cd.Name)
			} else {
				sample.HandNames = append(sample.HandNames, "?")
			}
		}

		hasOppHT := oppHTRate > 0 && rng.Float64() < oppHTRate
		p1Deck := oppDeck
		if hasOppHT {
			p1Deck = oppHTDeck
		}
		oppDisruptionsUsed := 0

		dCfg := ocgcore.DuelConfig{
			Seed:      [4]uint64{seedVal ^ 1, seedVal ^ 2, seedVal ^ 3, seedVal ^ 4},
			Flags:     protocol.DuelModeMR5,
			LP:        [2]uint32{8000, 8000},
			StartHand: [2]uint32{5, 5},
			DrawCount: [2]uint32{1, 1},
			MainDeck:  [2][]uint32{mainCopy, p1Deck},
			ExtraDeck: [2][]uint32{d.Extra, nil},
		}

		duel, err := env.NewDuel(dCfg)
		if err != nil {
			return err
		}
		defer duel.Close()

		bs := state.NewBoardState()
		res, err := duel.Step()
		if err != nil {
			return err
		}
		if err := bs.ApplyBatch(res.Messages); err != nil {
			return err
		}

		for step := 0; step < cfg.MaxDecisions; step++ {
			if jCtx.Err() != nil {
				return jCtx.Err()
			}
			if res.Status != ocgcore.StatusAwaiting {
				break
			}
			// Stop once Turn 1 finishes (Turn 2 starts)
			if bs.Turn >= 2 {
				break
			}

			frames, err := protocol.SplitCoreBatch(res.Messages)
			if err != nil {
				break
			}
			var promptFrame *protocol.RawMsg
			for i := len(frames) - 1; i >= 0; i-- {
				if protocol.IsPromptMsgType(frames[i].Type) {
					promptFrame = &frames[i]
					break
				}
			}
			if promptFrame == nil {
				break
			}
			pr, err := protocol.ParsePrompt(*promptFrame)
			if err != nil {
				break
			}
			resps, err := protocol.LegalResponses(pr, decl)
			if err != nil || len(resps) == 0 {
				break
			}

			var choice []byte
			if pr.Player() == 1 {
				if hasOppHT {
					if chainPr, isChain := pr.(*protocol.SelectChainPrompt); isChain {
						if oppDisruptionsUsed == 0 {
							best := math.Inf(-1)
							for _, r := range resps {
								sc := search.ScorePromptAction(pr, r, bs, lookup)
								if sc > best {
									best = sc
									choice = r
								}
							}
							if len(choice) >= 4 && int32(binary.LittleEndian.Uint32(choice[:4])) >= 0 {
								oppDisruptionsUsed++
								sample.OppDisrupted = true
							}
						} else if !chainPr.Forced {
							choice = protocol.EncodeI32Response(-1)
						} else {
							choice = resps[len(resps)-1]
						}
					} else {
						// Resolve follow-up prompts (e.g. Infinite Impermanence targeting) smartly.
						best := math.Inf(-1)
						for _, r := range resps {
							sc := search.ScorePromptAction(pr, r, bs, lookup)
							if sc > best {
								best = sc
								choice = r
							}
						}
					}
				} else {
					// Pure goldfish: opponent always passes.
					choice = resps[len(resps)-1]
				}
			} else {
				best := math.Inf(-1)
				for _, r := range resps {
					sc := search.ScorePromptAction(pr, r, bs, lookup)
					if sc > best {
						best = sc
						choice = r
					}
				}
				// Count productive non-EP/non-shuffle Turn-1 actions
				if _, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle && len(choice) >= 4 {
					cmd := binary.LittleEndian.Uint32(choice[:4]) & 0xffff
					if cmd <= 5 {
						sample.ActionsTaken++
					}
				}
			}

			if err := duel.Respond(choice); err != nil {
				break
			}
			res, err = duel.Step()
			if err != nil {
				break
			}
			if err := bs.ApplyBatch(res.Messages); err != nil {
				return err
			}
		}

		if err := bs.SyncFromDuel(duel); err != nil {
			return err
		}
		p0 := &bs.Players[0]
		for _, m := range p0.MZone {
			if m == nil {
				continue
			}
			sample.EndMonsters++
			if cd := lookup.Get(m.Code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
					sample.Disruptions++
				}
				if cd.RoleMask.Has(carddb.RoleBossPayoff) {
					sample.Bosses++
				}
			}
		}
		for _, s := range p0.SZone {
			if s == nil {
				continue
			}
			sample.EndBackrow++
			if cd := lookup.Get(s.Code); cd != nil {
				if cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate) {
					sample.Disruptions++
				}
			}
		}
		boardDisruptions := sample.Disruptions
		for _, h := range p0.Hand {
			cd := lookup.Get(h.Code)
			if cd != nil && cd.RoleMask.Has(carddb.RoleHandTrap) {
				sample.Disruptions++
			}
			// Exclude cards intentionally kept in hand as live disruption (HandTrap or QuickDisruption).
			if cd != nil && (cd.RoleMask.Has(carddb.RoleHandTrap) || cd.RoleMask.Has(carddb.RoleQuickDisruption)) {
				continue
			}
			if h.Code != 0 {
				sample.DeadHandCodes = append(sample.DeadHandCodes, h.Code)
			}
		}

		sample.EndBoardScore = search.ScoreBoard(bs, 0, lookup)
		sample.Playable = sample.ActionsTaken > 0 && (sample.EndMonsters > 0 || sample.EndBackrow > 0)
		if sample.OppDisrupted {
			sample.PlayedThroughHT = sample.Playable && (sample.EndMonsters > 0 || boardDisruptions > 0)
		}

		mu.Lock()
		results[idx] = sample
		completed++
		mu.Unlock()
		return nil
	})
	if err != nil {
		return Turn1Report{}, err
	}

	rep := Turn1Report{HandsSimulated: completed}
	if completed == 0 {
		return rep, nil
	}
	var sumScore, sumMon, sumBack, sumDis, sumBoss, sumPlay, sumDead float64
	var disruptedHands, playedThroughHands int
	deadHandsByCode := make(map[uint32]int)
	for i := 0; i < completed; i++ {
		r := results[i]
		sumScore += r.EndBoardScore
		sumMon += float64(r.EndMonsters)
		sumBack += float64(r.EndBackrow)
		sumDis += float64(r.Disruptions)
		sumBoss += float64(r.Bosses)
		sumDead += float64(len(r.DeadHandCodes))
		if r.Playable {
			sumPlay++
		}
		if r.OppDisrupted {
			disruptedHands++
			if r.PlayedThroughHT {
				playedThroughHands++
			}
		}
		if len(r.DeadHandCodes) > 0 {
			seen := make(map[uint32]bool, len(r.DeadHandCodes))
			for _, code := range r.DeadHandCodes {
				if !seen[code] {
					seen[code] = true
					deadHandsByCode[code]++
				}
			}
		}
	}
	fN := float64(completed)
	rep.PlayableRate = sumPlay / fN
	rep.AvgBoardScore = sumScore / fN
	rep.AvgMonsters = sumMon / fN
	rep.AvgBackrow = sumBack / fN
	rep.AvgDisruptions = sumDis / fN
	rep.AvgBossSummons = sumBoss / fN
	rep.AvgDeadCards = sumDead / fN
	rep.OppHandTrapRate = oppHTRate
	rep.HandsDisrupted = disruptedHands
	if disruptedHands > 0 {
		rep.PlayThroughHTRate = float64(playedThroughHands) / float64(disruptedHands)
	}

	if len(deadHandsByCode) > 0 {
		stats := make([]DeadCardStat, 0, len(deadHandsByCode))
		for code, cnt := range deadHandsByCode {
			cd := lookup.Get(code)
			name := ""
			if cd != nil {
				name = cd.Name
			}
			stats = append(stats, DeadCardStat{
				Code:      code,
				Name:      name,
				DeadHands: cnt,
				DeadRate:  float64(cnt) / fN,
				IsBrick:   isBrickCard(cd),
			})
		}
		sort.Slice(stats, func(i, j int) bool {
			if stats[i].DeadRate != stats[j].DeadRate {
				return stats[i].DeadRate > stats[j].DeadRate
			}
			if stats[i].DeadHands != stats[j].DeadHands {
				return stats[i].DeadHands > stats[j].DeadHands
			}
			return stats[i].Code < stats[j].Code
		})
		if len(stats) > 10 {
			stats = stats[:10]
		}
		rep.TopDeadCards = stats
	}

	sampleN := 8
	if completed < sampleN {
		sampleN = completed
	}
	rep.SampleHands = results[:sampleN]
	return rep, nil
}

// CardRef represents one card entry in a test-hand trace, end-board summary, or splash preview.
type CardRef struct {
	Code     uint32   `json:"code"`
	Name     string   `json:"name"`
	Copies   int      `json:"copies,omitempty"`
	Section  string   `json:"section,omitempty"`
	Roles    []string `json:"roles,omitempty"`
	Type     string   `json:"type_label,omitempty"`
	Position string   `json:"position,omitempty"`
	ATK      int32    `json:"atk,omitempty"`
	DEF      int32    `json:"def,omitempty"`
	Reason   string   `json:"reason,omitempty"`
}

// TraceStep captures one Turn-1 decision taken by the bot during SimulateSingleHandTrace.
type TraceStep struct {
	Step       int    `json:"step"`
	ActionType string `json:"action_type"`
	CardCode   uint32 `json:"card_code,omitempty"`
	CardName   string `json:"card_name,omitempty"`
	Detail     string `json:"detail,omitempty"`
	SelfLP     int32  `json:"self_lp"`
	HandCount  int    `json:"hand_count"`
	MZoneCount int    `json:"mzone_count"`
	SZoneCount int    `json:"szone_count"`
	GraveCount int    `json:"grave_count"`
}

// EndBoardSummary summarizes the final Turn-1 board after playing out a test hand.
type EndBoardSummary struct {
	MZone         []CardRef `json:"mzone"`
	SZone         []CardRef `json:"szone"`
	Hand          []CardRef `json:"hand"`
	Grave         []CardRef `json:"grave"`
	RemovedCount  int       `json:"removed_count"`
	Disruptions   int       `json:"disruptions"`
	EndBoardScore float64   `json:"end_board_score"`
	Playable      bool      `json:"playable"`
}

// HandTraceConfig controls SimulateSingleHandTrace.
type HandTraceConfig struct {
	GoingSecond  bool
	Seed         uint64
	PlayOut      bool
	MaxDecisions int
	ThinkBudget  time.Duration
	HandOverride []uint32
}

// HandTraceResult returns the drawn test hand, ordered Turn-1 trace steps, and final end board.
type HandTraceResult struct {
	Seed         uint64           `json:"seed"`
	GoingSecond  bool             `json:"going_second"`
	PlayedOut    bool             `json:"played_out"`
	SimAvailable bool             `json:"sim_available"`
	OpeningHand  []CardRef        `json:"opening_hand"`
	Steps        []TraceStep      `json:"steps"`
	EndBoard     *EndBoardSummary `json:"end_board,omitempty"`
}

// SimulateSingleHandTrace draws a 5-card (Going 1st) or 6-card (Going 2nd) test hand and,
// when PlayOut is true and pool != nil, plays out Turn 1 in ocgcore using search.Engine
// while recording every action and the resulting end board.
func SimulateSingleHandTrace(
	ctx context.Context,
	d *Deck,
	pool *ocgcore.WorkerPool,
	lookup *search.CardLookup,
	cfg HandTraceConfig,
) (HandTraceResult, error) {
	if d == nil || len(d.Main) < 5 {
		return HandTraceResult{}, fmt.Errorf("main deck must contain at least 5 cards")
	}
	seed := cfg.Seed
	if seed == 0 {
		seed = uint64(time.Now().UnixNano())
	}
	if cfg.MaxDecisions <= 0 {
		cfg.MaxDecisions = 60
	}
	handSize := 5
	if cfg.GoingSecond {
		handSize = 6
	}
	if handSize > len(d.Main) {
		handSize = len(d.Main)
	}

	makeCardRef := func(code uint32, pos uint32, atk, def int32) CardRef {
		ref := CardRef{Code: code, Name: fmt.Sprintf("Card #%d", code), ATK: atk, DEF: def}
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil {
				ref.Name = cd.Name
				ref.Roles = cd.RoleMask.Names()
				ref.Type = FormatCardTypeLabel(cd)
				if ref.ATK == 0 && cd.ATK > 0 {
					ref.ATK = cd.ATK
				}
				if ref.DEF == 0 && cd.DEF > 0 {
					ref.DEF = cd.DEF
				}
			}
		}
		switch {
		case (pos & protocol.PosFaceUpAttack) != 0:
			ref.Position = "ATK"
		case (pos & protocol.PosFaceUpDefense) != 0:
			ref.Position = "DEF"
		case (pos & protocol.PosFaceDownDefense) != 0:
			ref.Position = "Set DEF"
		case (pos & protocol.PosFaceDown) != 0:
			ref.Position = "Set"
		case (pos & protocol.PosFaceUp) != 0:
			ref.Position = "Face-Up"
		}
		return ref
	}

	// Build deterministic opening hand + remaining deck (respecting optional HandOverride).
	rng := rand.New(rand.NewSource(int64(seed)))
	poolCards := append([]uint32(nil), d.Main...)
	rng.Shuffle(len(poolCards), func(i, j int) { poolCards[i], poolCards[j] = poolCards[j], poolCards[i] })

	var openingCodes []uint32
	if len(cfg.HandOverride) > 0 {
		rem := make([]uint32, 0, len(poolCards))
		want := make(map[uint32]int, len(cfg.HandOverride))
		for _, c := range cfg.HandOverride {
			if c != 0 {
				want[c]++
			}
		}
		for _, c := range poolCards {
			if want[c] > 0 && len(openingCodes) < handSize {
				openingCodes = append(openingCodes, c)
				want[c]--
				continue
			}
			rem = append(rem, c)
		}
		poolCards = rem
	}
	for len(openingCodes) < handSize && len(poolCards) > 0 {
		openingCodes = append(openingCodes, poolCards[0])
		poolCards = poolCards[1:]
	}

	out := HandTraceResult{
		Seed:         seed,
		GoingSecond:  cfg.GoingSecond,
		PlayedOut:    false,
		SimAvailable: pool != nil,
		OpeningHand:  make([]CardRef, 0, len(openingCodes)),
		Steps:        []TraceStep{},
	}
	for _, c := range openingCodes {
		out.OpeningHand = append(out.OpeningHand, makeCardRef(c, 0, 0, 0))
	}

	if !cfg.PlayOut || pool == nil {
		return out, nil
	}

	// Play out Turn 1 on an ocgcore worker thread using search.Engine (tactical mode avoids nested pool deadlock).
	engine := search.NewEngine(nil, lookup, search.Config{
		ThinkBudget: cfg.ThinkBudget,
	})
	var decl []protocol.DeclarableCard
	if lookup != nil {
		decl = lookup.Declarable
	}

	err := pool.Submit(ctx, func(jCtx context.Context, env *ocgcore.Env) error {
		// Construct shadow-state duel with the exact drawn opening hand in LocationHand and remaining deck in LocationDeck.
		placed := make([]ocgcore.PlacedCard, 0, len(d.Main)+len(d.Extra)+40)
		for _, code := range openingCodes {
			placed = append(placed, ocgcore.PlacedCard{
				Code: code, Owner: 0, Con: 0, Loc: protocol.LocationHand, Seq: 0, Pos: protocol.PosFaceDown,
			})
		}
		for _, code := range poolCards {
			placed = append(placed, ocgcore.PlacedCard{
				Code: code, Owner: 0, Con: 0, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense,
			})
		}
		for _, code := range d.Extra {
			placed = append(placed, ocgcore.PlacedCard{
				Code: code, Owner: 0, Con: 0, Loc: protocol.LocationExtra, Seq: 0, Pos: protocol.PosFaceDownDefense,
			})
		}
		// Goldfish opponent deck of 40 vanilla monsters (5 in hand, 35 in deck).
		for i := 0; i < 5; i++ {
			placed = append(placed, ocgcore.PlacedCard{
				Code: 89631139, Owner: 1, Con: 1, Loc: protocol.LocationHand, Seq: 0, Pos: protocol.PosFaceDown,
			})
		}
		for i := 0; i < 35; i++ {
			placed = append(placed, ocgcore.PlacedCard{
				Code: 89631139, Owner: 1, Con: 1, Loc: protocol.LocationDeck, Seq: 0, Pos: protocol.PosFaceDownDefense,
			})
		}

		sCfg := ocgcore.StateConfig{
			Seed:       [4]uint64{seed ^ 0x1111, seed ^ 0x2222, seed ^ 0x3333, seed ^ 0x4444},
			Flags:      protocol.DuelModeMR5,
			LP:         [2]uint32{8000, 8000},
			TurnPlayer: 0,
			Cards:      placed,
		}
		duel, derr := env.NewDuelFromState(sCfg)
		if derr != nil {
			return derr
		}
		defer duel.Close()

		bs := state.NewBoardState()
		res, serr := duel.Step()
		if serr != nil {
			return serr
		}
		if err := bs.ApplyBatch(res.Messages); err != nil {
			return err
		}
		if err := bs.SyncFromDuel(duel); err != nil {
			return err
		}

		seenIdle := make(map[string]int)
		actionsTaken := 0

		for step := 0; step < cfg.MaxDecisions; step++ {
			if jCtx.Err() != nil {
				return jCtx.Err()
			}
			if res.Status != ocgcore.StatusAwaiting || bs.Turn >= 2 {
				break
			}
			frames, ferr := protocol.SplitCoreBatch(res.Messages)
			if ferr != nil {
				break
			}
			var promptFrame *protocol.RawMsg
			for i := len(frames) - 1; i >= 0; i-- {
				if protocol.IsPromptMsgType(frames[i].Type) {
					promptFrame = &frames[i]
					break
				}
			}
			if promptFrame == nil {
				break
			}
			pr, perr := protocol.ParsePrompt(*promptFrame)
			if perr != nil {
				break
			}

			var choice []byte
			if pr.Player() == 1 {
				resps, lerr := protocol.LegalResponses(pr, decl)
				if lerr != nil || len(resps) == 0 {
					break
				}
				choice = resps[len(resps)-1]
			} else {
				sr, cerr := engine.ChooseAction(jCtx, bs, pr, nil, nil, nil)
				if cerr != nil || len(sr.Response) == 0 {
					break
				}
				choice = sr.Response
				if idle, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle {
					key := fmt.Sprintf("%x:%s", bs.StateHash(), search.CanonicalActionKey(pr, choice))
					seenIdle[key]++
					if seenIdle[key] >= 3 && idle.CanEP {
						choice = protocol.EncodeCmdResponse(7, 0)
					}
				}
			}

			var recStep *TraceStep
			if pr.Player() == 0 {
				recStep = describeTraceStep(len(out.Steps)+1, pr, choice, lookup)
				if _, isIdle := pr.(*protocol.SelectIdleCmdPrompt); isIdle && len(choice) >= 4 {
					if (binary.LittleEndian.Uint32(choice[:4]) & 0xffff) <= 5 {
						actionsTaken++
					}
				}
			}

			if rerr := duel.Respond(choice); rerr != nil {
				break
			}
			res, serr = duel.Step()
			if serr != nil {
				break
			}
			if err := bs.ApplyBatch(res.Messages); err != nil {
				return err
			}
			if recStep != nil {
				if err := bs.SyncFromDuel(duel); err != nil {
					return err
				}
				mCnt, sCnt := 0, 0
				for _, m := range bs.Players[0].MZone {
					if m != nil {
						mCnt++
					}
				}
				for _, s := range bs.Players[0].SZone {
					if s != nil {
						sCnt++
					}
				}
				recStep.SelfLP = bs.Players[0].LP
				recStep.HandCount = len(bs.Players[0].Hand)
				recStep.MZoneCount = mCnt
				recStep.SZoneCount = sCnt
				recStep.GraveCount = len(bs.Players[0].Grave)
				out.Steps = append(out.Steps, *recStep)
				if recStep.ActionType == "End Turn" {
					break
				}
			}
		}

		if err := bs.SyncFromDuel(duel); err != nil {
			return err
		}
		p0 := &bs.Players[0]
		eb := &EndBoardSummary{
			MZone:         []CardRef{},
			SZone:         []CardRef{},
			Hand:          []CardRef{},
			Grave:         []CardRef{},
			RemovedCount:  len(p0.Removed),
			EndBoardScore: math.Round(search.ScoreBoard(bs, 0, lookup)*100) / 100,
		}
		for _, m := range p0.MZone {
			if m == nil {
				continue
			}
			eb.MZone = append(eb.MZone, makeCardRef(m.Code, m.Position, m.Attack, m.Defense))
			if lookup != nil {
				if cd := lookup.Get(m.Code); cd != nil && (cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate)) {
					eb.Disruptions++
				}
			}
		}
		for _, s := range p0.SZone {
			if s == nil {
				continue
			}
			eb.SZone = append(eb.SZone, makeCardRef(s.Code, s.Position, 0, 0))
			if lookup != nil {
				if cd := lookup.Get(s.Code); cd != nil && (cd.RoleMask.Has(carddb.RoleNegate) || cd.RoleMask.Has(carddb.RoleOmniNegate) || cd.RoleMask.Has(carddb.RoleQuickDisruption) || cd.RoleMask.Has(carddb.RoleFloodgate)) {
					eb.Disruptions++
				}
			}
		}
		for _, h := range p0.Hand {
			eb.Hand = append(eb.Hand, makeCardRef(h.Code, h.Position, 0, 0))
			if lookup != nil {
				if cd := lookup.Get(h.Code); cd != nil && cd.RoleMask.Has(carddb.RoleHandTrap) {
					eb.Disruptions++
				}
			}
		}
		for _, g := range p0.Grave {
			eb.Grave = append(eb.Grave, makeCardRef(g.Code, g.Position, 0, 0))
		}
		eb.Playable = actionsTaken > 0 && (len(eb.MZone) > 0 || len(eb.SZone) > 0)
		out.EndBoard = eb
		out.PlayedOut = true
		return nil
	})
	if err != nil {
		return out, err
	}
	return out, nil
}

func describeTraceStep(stepNum int, pr protocol.Prompt, resp []byte, lookup *search.CardLookup) *TraceStep {
	cardName := func(code uint32) string {
		if code == 0 {
			return ""
		}
		if lookup != nil {
			if cd := lookup.Get(code); cd != nil {
				return cd.Name
			}
		}
		return fmt.Sprintf("Card #%d", code)
	}
	switch p := pr.(type) {
	case *protocol.SelectIdleCmdPrompt:
		if len(resp) < 4 {
			return nil
		}
		v := binary.LittleEndian.Uint32(resp[:4])
		cmd := v & 0xffff
		idx := int(v >> 16)
		switch cmd {
		case 0:
			if idx < len(p.Summonable) {
				c := p.Summonable[idx]
				return &TraceStep{Step: stepNum, ActionType: "Normal Summon", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		case 1:
			if idx < len(p.SpSummonable) {
				c := p.SpSummonable[idx]
				return &TraceStep{Step: stepNum, ActionType: "Special Summon", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		case 2:
			if idx < len(p.Reposable) {
				c := p.Reposable[idx]
				return &TraceStep{Step: stepNum, ActionType: "Change Position", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		case 3:
			if idx < len(p.MSetable) {
				c := p.MSetable[idx]
				return &TraceStep{Step: stepNum, ActionType: "Set Monster", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		case 4:
			if idx < len(p.SSetable) {
				c := p.SSetable[idx]
				return &TraceStep{Step: stepNum, ActionType: "Set Spell/Trap", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		case 5:
			if idx < len(p.Activatables) {
				c := p.Activatables[idx]
				return &TraceStep{Step: stepNum, ActionType: "Activate Effect", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		case 6:
			return &TraceStep{Step: stepNum, ActionType: "Enter Battle Phase"}
		case 7:
			return &TraceStep{Step: stepNum, ActionType: "End Turn"}
		}
	case *protocol.SelectChainPrompt:
		if len(resp) >= 4 {
			ch := int32(binary.LittleEndian.Uint32(resp[:4]))
			if ch >= 0 && int(ch) < len(p.Chains) {
				c := p.Chains[ch]
				return &TraceStep{Step: stepNum, ActionType: "Chain Effect", CardCode: c.Code, CardName: cardName(c.Code)}
			}
		}
		return nil
	case *protocol.SelectEffectYNPrompt:
		if len(resp) >= 4 && int32(binary.LittleEndian.Uint32(resp[:4])) == 1 {
			return &TraceStep{Step: stepNum, ActionType: "Trigger Effect", CardCode: p.Code, CardName: cardName(p.Code)}
		}
		return nil
	case *protocol.SelectCardPrompt:
		if len(resp) >= 8 {
			cnt := int(binary.LittleEndian.Uint32(resp[4:8]))
			var names []string
			var firstCode uint32
			for i := 0; i < cnt && 8+4*(i+1) <= len(resp); i++ {
				idx := int(binary.LittleEndian.Uint32(resp[8+4*i : 12+4*i]))
				if idx >= 0 && idx < len(p.Cards) {
					if firstCode == 0 {
						firstCode = p.Cards[idx].Code
					}
					names = append(names, cardName(p.Cards[idx].Code))
				}
			}
			if len(names) > 0 {
				return &TraceStep{Step: stepNum, ActionType: "Select Card", CardCode: firstCode, CardName: names[0], Detail: strings.Join(names, ", ")}
			}
		}
		return nil
	}
	return nil
}
