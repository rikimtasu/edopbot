package protocol

import "encoding/binary"

// ViewerMessage applies the server's privacy rules before either client sees
// a core frame. Keep the original intact for the observer and full replay.
func ViewerMessage(f RawMsg, viewer byte) (RawMsg, bool) {
	return ViewerMessageWithDialect(f, viewer, DialectEDOPro)
}

// ViewerMessageWithDialect filters the frame before it reaches a seat's
// BoardState or BeliefTracker. Classic messages use shorter counts/locations.
func ViewerMessageWithDialect(f RawMsg, viewer byte, dialect ProtocolDialect) (RawMsg, bool) {
	b := f.Body
	le := binary.LittleEndian
	classic := dialect == DialectYGOPro
	header, locSize := 5, 10
	if classic {
		header, locSize = 2, 4
	}
	hide := func(at int) {
		if at+4 <= len(b) {
			if &f.Body[0] == &b[0] {
				f.Body = append([]byte(nil), b...)
			}
			clear(f.Body[at : at+4])
		}
	}
	switch f.Type {
	case MsgHint:
		if len(b) < 2 {
			return f, false
		}
		switch b[0] {
		case HintSkill, HintEvent, HintMessage, HintSelectMsg, HintEffect:
			return f, b[1] == viewer
		case HintOpSelected, HintRace, HintAttrib, HintCode, HintNumber, HintZone:
			return f, b[1] != viewer
		}
	case MsgConfirmCards:
		return f, len(b) > 0 && b[0] == viewer
	case MsgDraw:
		if classic && len(b) >= header && b[0] != viewer {
			for off := header; off+4 <= len(b); off += 4 {
				if le.Uint32(b[off:])&0x80000000 == 0 { // high bit marks a public draw
					hide(off)
				}
			}
		} else if len(b) >= 5 && b[0] != viewer {
			for off := 5; off+8 <= len(b); off += 8 {
				if le.Uint32(b[off+4:])&PosFaceUp == 0 {
					hide(off)
				}
			}
		}
	case MsgShuffleHand, MsgShuffleExtra:
		if len(b) >= header && b[0] != viewer {
			for off := header; off+4 <= len(b); off += 4 {
				hide(off)
			}
		}
	case MsgSet:
		hide(0)
	case MsgMove, MsgSpSummoning, MsgSwap:
		maskAt := func(codeOffset, locOffset int) {
			if locOffset+locSize > len(b) {
				return
			}
			c, l := b[locOffset], b[locOffset+1]
			pos := uint32(b[locOffset+3])
			if !classic {
				pos = le.Uint32(b[locOffset+6:])
			}
			if c != viewer && isHiddenLocation(l, pos) {
				hide(codeOffset)
			}
		}
		if f.Type == MsgMove {
			maskAt(0, 4+locSize)
		} else {
			maskAt(0, 4)
		}
		if f.Type == MsgSwap {
			maskAt(4+locSize, 8+locSize)
		}
	}
	return f, true
}

// VisitConfirmedCards decodes a reveal visible to this seat. CONFIRM_CARDS
// names a viewer, whereas CONFIRM_DECKTOP and CONFIRM_EXTRATOP name the deck
// owner and are public. Classic cores before 0x1361 omit the skip-panel byte.
func VisitConfirmedCards(f RawMsg, dialect ProtocolDialect, viewer uint8, visit func(code uint32, controller, location uint8)) {
	b := f.Body
	if len(b) < 2 || f.Type == MsgConfirmCards && b[0] != viewer {
		return
	}
	header, width := 5, 10
	var count int
	if dialect == DialectYGOPro {
		header, width = 2, 7
		if f.Type == MsgConfirmCards && len(b) >= 3 && len(b) == 3+int(b[2])*width {
			header++
		}
		count = int(b[header-1])
	} else {
		if len(b) < header {
			return
		}
		count = int(binary.LittleEndian.Uint32(b[1:5]))
	}
	if count != (len(b)-header)/width || (len(b)-header)%width != 0 {
		return
	}
	for off := header; off < len(b); off += width {
		if code := binary.LittleEndian.Uint32(b[off:]); code != 0 {
			visit(code, b[off+4]&1, b[off+5])
		}
	}
}

// MaskSelection redacts opponent card codes in a parsed prompt in place.
// Both clients resolve the opponent's public targets by location. Core
// selection packets can also contain the identities of face-down cards.
func MaskSelection(p Prompt) {
	mask := func(cards []SelectCardItem) {
		for i, c := range cards {
			if c.Loc.Controller != p.Player() {
				cards[i].Code = 0
			}
		}
	}
	switch q := p.(type) {
	case *SelectCardPrompt:
		mask(q.Cards)
	case *SelectUnselectCardPrompt:
		mask(q.SelectCards)
		mask(q.UnselectCards)
	case *SelectTributePrompt:
		for i, c := range q.Cards {
			if c.Controller != p.Player() {
				q.Cards[i].Code = 0
			}
		}
	}
}

func isHiddenLocation(loc uint8, pos uint32) bool {
	if (loc & uint8(LocationOverlay)) != 0 {
		return false
	}
	switch uint32(loc) {
	case LocationDeck, LocationHand:
		return true
	case LocationExtra:
		return (pos & PosFaceUp) == 0
	case LocationMZone, LocationSZone, LocationRemoved:
		return (pos & PosFaceDown) != 0
	default:
		return false
	}
}
