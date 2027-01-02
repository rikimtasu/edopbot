package search

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"time"

	"edopbot/internal/ocgcore"
	"edopbot/internal/protocol"
	"edopbot/internal/state"
)

// The core cannot clone a pending chain. Rebuild the last open position and
// replay only our own decisions. Discard the window on any opposing activity.
type resolutionWindow struct {
	before *state.BoardState
	battle bool
	steps  []string
}

func materialKey(code uint32, loc protocol.LocInfo) string {
	seq := canonicalLocSeq(loc.Location, loc.Sequence)
	if code == 0 && (uint32(loc.Location) == protocol.LocationGrave || uint32(loc.Location) == protocol.LocationRemoved) {
		// An incomplete refresh doesn't make unidentified cards equivalent.
		seq = loc.Sequence
	}
	return fmt.Sprintf("%d@%d:%d:%d", code, loc.Controller&1, loc.Location, seq)
}

// The server can mask every opposing code in a selection packet, including
// public targets. Resolve those slots before grouping choices or replaying a
// selection. Never consult a hidden zone or modify the received packet.
func publicSelection(p protocol.Prompt, st *state.BoardState) protocol.Prompt {
	if st == nil || p == nil {
		return p
	}
	opp := 1 - (p.Player() & 1)
	resolve := func(items []protocol.SelectCardItem) []protocol.SelectCardItem {
		out := items
		copied := false
		for i, item := range items {
			if item.Code != 0 || item.Loc.Controller&1 != opp {
				continue
			}
			if code := publicTargetCode(&st.Players[opp], item.Loc); code != 0 {
				if !copied {
					out = slices.Clone(items)
					copied = true
				}
				out[i].Code = code
			}
		}
		return out
	}
	switch pr := p.(type) {
	case *protocol.SelectCardPrompt:
		q := *pr
		q.Cards = resolve(pr.Cards)
		return &q
	case *protocol.SelectUnselectCardPrompt:
		q := *pr
		q.SelectCards, q.UnselectCards = resolve(pr.SelectCards), resolve(pr.UnselectCards)
		return &q
	}
	return p
}

func publicTargetCode(ps *state.PlayerState, loc protocol.LocInfo) uint32 {
	i := loc.Sequence
	switch uint32(loc.Location) {
	case protocol.LocationMZone:
		if i < uint32(len(ps.MZone)) && isFaceUpFieldCard(ps.MZone[i]) {
			return ps.MZone[i].Code
		}
	case protocol.LocationSZone:
		if i < uint32(len(ps.SZone)) && isFaceUpFieldCard(ps.SZone[i]) {
			return ps.SZone[i].Code
		}
	case protocol.LocationGrave:
		if i < uint32(len(ps.Grave)) {
			return ps.Grave[i].Code
		}
	case protocol.LocationRemoved:
		if i < uint32(len(ps.Removed)) && isFaceUpFieldCard(&ps.Removed[i]) {
			return ps.Removed[i].Code
		}
	}
	return 0
}

func isResolutionChoice(pr protocol.Prompt) bool {
	switch pr.(type) {
	case *protocol.SelectCardPrompt, *protocol.SelectUnselectCardPrompt, *protocol.SelectTributePrompt, *protocol.SelectSumPrompt, *protocol.SelectOptionPrompt, *protocol.SelectEffectYNPrompt:
		return true
	case *protocol.SelectChainPrompt:
		// Only compare our own optional triggers. An opponent's response
		// invalidates the snapshot, so reactive chains use timing scores.
		ch := pr.(*protocol.SelectChainPrompt)
		return len(ch.Chains) > 0 && ch.SpeCount > 0 && !ch.Forced
	}
	return false
}

var swapOwners = strings.NewReplacer("@1:", "@0:", "@0:", "@1:")

// The acting player is always seat zero in an idle shadow. Keep field slots
// distinct, and remap a search target by identity if the list order changes.
func resolutionKey(p protocol.Prompt, resp []byte) string {
	if chain, ok := p.(*protocol.SelectChainPrompt); ok && len(resp) == 4 && int32(binary.LittleEndian.Uint32(resp)) == -1 {
		// An earlier, unrelated pass window must not consume the test
		// response intended for these particular simultaneous triggers.
		var offers []string
		for i := range chain.Chains {
			offers = append(offers, canonicalActionKey(chain, protocol.EncodeI32Response(int32(i))))
		}
		slices.Sort(offers)
		return "pass:" + strings.Join(offers, ",")
	}
	if yn, ok := p.(*protocol.SelectEffectYNPrompt); ok {
		return fmt.Sprintf("%s:%d", canonicalActionKey(p, resp), yn.Desc)
	}
	if yn, ok := p.(*protocol.SelectYesNoPrompt); ok {
		return fmt.Sprintf("%s:%d", canonicalActionKey(p, resp), yn.Desc)
	}
	if p.Player()&1 == 0 {
		return canonicalActionKey(p, resp)
	}
	if _, ok := p.(*protocol.SelectPlacePrompt); ok {
		resp = slices.Clone(resp)
		for i := 0; i < len(resp); i += 3 {
			resp[i] ^= 1
		}
	}
	return swapOwners.Replace(canonicalActionKey(p, resp))
}

func (w *resolutionWindow) valid(st *state.BoardState, me uint8) bool {
	if w == nil || st == nil || w.before.Turn != st.Turn || w.before.TurnPlayer != me || st.TurnPlayer != me ||
		st.Phase != w.before.Phase || st.OpponentInterruptionCount != w.before.OpponentInterruptionCount || len(w.steps) > 16 {
		return false
	}
	for _, link := range st.CurrentChain {
		if link.Controller&1 != me || link.Negated {
			return false
		}
	}
	return true
}

func (e *Engine) noteResolution(st *state.BoardState, pr protocol.Prompt, resp []byte) {
	e.memoryMu.Lock()
	defer e.memoryMu.Unlock()
	me := pr.Player() & 1
	if idle, ok := pr.(*protocol.SelectIdleCmdPrompt); ok {
		e.resolution = nil
		if len(resp) != 4 || st.TurnPlayer != me || len(st.CurrentChain) != 0 || hasBattleEquip(st) {
			return
		}
		switch binary.LittleEndian.Uint16(resp) {
		case 0, 1, 5:
			e.resolution = &resolutionWindow{before: st.Clone(), battle: idle.CanBP, steps: []string{resolutionKey(pr, resp)}}
		}
		return
	}
	if len(resp) == 0 || !e.resolution.valid(st, me) {
		e.resolution = nil
		return
	}
	key := resolutionKey(pr, resp)
	if key != "pass:" {
		e.resolution.steps = append(e.resolution.steps, key)
	}
}

func (e *Engine) compareResolution(ctx context.Context, st *state.BoardState, pr protocol.Prompt, edges []legalEdge, live *LiveContext) (SearchResult, bool) {
	me := pr.Player() & 1
	e.memoryMu.Lock()
	if !e.resolution.valid(st, me) {
		e.memoryMu.Unlock()
		return SearchResult{}, false
	}
	w := *e.resolution
	w.steps = slices.Clone(w.steps)
	e.memoryMu.Unlock()
	// Keep explicit protection, lethal and engine choices. Compare distinct
	// plausible alternatives; don't force cancellations or undo material picks.
	if edges[0].rawPrior >= 30 || edges[0].rawPrior-edges[1].rawPrior > 12 {
		return SearchResult{}, false
	}
	var keys []string
	for _, edge := range edges[:min(3, len(edges))] {
		if strings.Contains(edge.key, "cancel") || strings.Contains(edge.key, "unsel:") || edge.rawPrior < edges[0].rawPrior-12 {
			break
		}
		keys = append(keys, resolutionKey(pr, edge.rootResp))
	}
	if len(keys) < 2 {
		return SearchResult{}, false
	}
	work, cancel := context.WithTimeout(ctx, min(65*time.Millisecond, e.cfg.ThinkBudget/3))
	defer cancel()
	// Choose the world without seeding it from concealed card identities.
	rng := rand.New(rand.NewSource(int64(w.before.Turn)*1009 + int64(w.before.SelfActionsThisTurn)))
	cfg := e.buildShadowStateConfig(w.before, me, me, w.battle, live, e.oppFallbackPool, rng)
	// One worker compares the alternatives in the same determinization.
	// Publish only a complete batch. Submit can return before a timed-out
	// worker, so no worker writes directly to the live engine's result.
	results := make(chan []float64, 1)
	err := e.pool.Submit(work, func(job context.Context, env *ocgcore.Env) error {
		values := make([]float64, len(keys))
		for i, key := range keys {
			score, ok := w.trial(job, env, cfg, key, e.lookup)
			if !ok {
				return nil
			}
			values[i] = score
		}
		results <- values
		return nil
	})
	if err != nil || work.Err() != nil || len(results) == 0 {
		return SearchResult{}, false
	}
	return chooseResolution(edges, <-results, func(challenger int) ([2]float64, bool) {
		// The same new hidden cards and random seed for both finalists.
		// Don't extend the original deadline or publish half a comparison.
		if work.Err() != nil {
			return [2]float64{}, false
		}
		second := e.buildShadowStateConfig(w.before, me, me, w.battle, live, e.oppFallbackPool, rng)
		pair := make(chan [2]float64, 1)
		err := e.pool.Submit(work, func(job context.Context, env *ocgcore.Env) error {
			var scores [2]float64
			for i, j := range [2]int{0, challenger} {
				v, ok := w.trial(job, env, second, keys[j], e.lookup)
				if !ok {
					return nil
				}
				scores[i] = v
			}
			pair <- scores
			return nil
		})
		if err != nil || work.Err() != nil || len(pair) == 0 {
			return [2]float64{}, false
		}
		return <-pair, true
	})
}

// A single favorable draw can make an inferior target look strong. After a
// three-way screen, challenge the tactical default with just the best rival.
func chooseResolution(edges []legalEdge, values []float64, repeat func(int) ([2]float64, bool)) (SearchResult, bool) {
	best := 0
	for i := range values {
		values[i] += 0.55 * edges[i].rawPrior
		if values[i] > values[best] {
			best = i
		}
	}
	if values[best]-values[0] < 0.75 {
		best = 0
	}
	visits := []int{1, 1, 1}
	sims := len(values)
	if len(values) == 3 && best != 0 {
		pair, ok := repeat(best)
		if !ok {
			return SearchResult{}, false
		}
		for i, j := range [2]int{0, best} {
			values[j] = (values[j] + pair[i] + 0.55*edges[j].rawPrior) / 2
			visits[j]++
		}
		sims += 2
		if values[best]-values[0] < 0.75 {
			best = 0
		}
	}
	out := SearchResult{Response: edges[best].rootResp, Score: values[best], Simulations: sims}
	for i, v := range values {
		out.Candidates = append(out.Candidates, CandidateEval{Key: edges[i].key, Visits: visits[i], VisitShare: float64(visits[i]) / float64(sims), MeanScore: v, EVDelta: v - values[best], Chosen: i == best})
	}
	return out, true
}

// Continue each choice to a common evaluation boundary: the next open
// position. No sampled response bytes are ever returned to the caller.
func (w resolutionWindow) trial(ctx context.Context, env *ocgcore.Env, cfg ocgcore.StateConfig, key string, lookup *CardLookup) (float64, bool) {
	if ctx.Err() != nil {
		return 0, false
	}
	duel, err := env.NewDuelFromState(cfg)
	if err != nil {
		return 0, false
	}
	defer duel.Close()
	sim := state.NewBoardState()
	dialect := duel.ProtocolDialect()
	res, err := duel.Step()
	if err != nil || sim.ApplyBatchWithDialect(res.Messages, dialect) != nil {
		return 0, false
	}
	idle, _, ok := stepShadowUntilIdle(ctx, duel, sim, res, lookup.Declarable)
	if !ok || idle == nil || sim.SyncFromDuel(duel) != nil {
		return 0, false
	}
	copyActivatedThisTurn(w.before, sim)
	var pr protocol.Prompt = idle
	steps := append(slices.Clone(w.steps), key)
	for range 40 {
		if ctx.Err() != nil {
			return 0, false
		}
		if _, idle := pr.(*protocol.SelectIdleCmdPrompt); idle && len(steps) == 0 {
			if sim.SyncFromDuel(duel) != nil {
				return 0, false
			}
			return ScoreBoard(sim, 0, lookup), true
		}
		legal, err := LegalResponsesForSearch(pr, sim, lookup)
		if err != nil || len(legal) == 0 {
			return 0, false
		}
		var choice []byte
		if pr.Player()&1 == 0 && len(steps) > 0 {
			for _, r := range legal {
				if resolutionKey(pr, r) == steps[0] {
					choice = r
					steps = steps[1:]
					break
				}
			}
		}
		if choice == nil {
			if chain, ok := pr.(*protocol.SelectChainPrompt); ok && !chain.Forced && (pr.Player()&1 != 0 || len(steps) > 0) {
				choice = protocol.EncodeI32Response(-1)
			} else if len(steps) == 0 && pr.Player()&1 == 0 {
				choice = bestDeterministicPromptResponse(pr, legal, sim, lookup)
			} else {
				return 0, false
			}
		}
		if duel.Respond(choice) != nil {
			return 0, false
		}
		res, err = duel.Step()
		if err != nil || res.Status == ocgcore.StatusError || res.Status == ocgcore.StatusRetry || sim.ApplyBatchWithDialect(res.Messages, dialect) != nil {
			return 0, false
		}
		if res.Status == ocgcore.StatusEnd {
			if len(steps) != 0 {
				return 0, false
			}
			sim.Winner = int8(res.Winner)
			return ScoreBoard(sim, 0, lookup), true
		}
		pr, ok = extractLastPromptWithDialect(res.Messages, dialect)
		if !ok {
			return 0, false
		}
	}
	return 0, false
}
