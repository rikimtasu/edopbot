package protocol

import (
	"encoding/binary"
	"fmt"
	"io"
	"unicode/utf16"
)

// ProtocolDialect selects the TCP packet and OCG message layout used by a server.
type ProtocolDialect string

const (
	DialectEDOPro ProtocolDialect = "edopro"
	DialectYGOPro ProtocolDialect = "ygopro"
)

func (d ProtocolDialect) normalized() ProtocolDialect {
	if d == DialectYGOPro {
		return DialectYGOPro
	}
	return DialectEDOPro
}

// NormalizeProtocolDialect maps unknown or empty values to the backwards-compatible EDOPro dialect.
func NormalizeProtocolDialect(d ProtocolDialect) ProtocolDialect { return d.normalized() }

// ProVersion is EDOPro's legacy 16-bit PRO_VERSION (0x1354 in game.cpp).
const ProVersion uint16 = 0x1354

// Error type constants from network.h (ERROR_TYPE).
const (
	ErrTypeJoin uint8 = 0x1
	ErrTypeDeck uint8 = 0x2
	ErrTypeSide uint8 = 0x3
	ErrTypeVer  uint8 = 0x4
	ErrTypeVer2 uint8 = 0x5
)

// Player change status flags from network.h.
const (
	PlayerChangeObserve  uint8 = 0x8
	PlayerChangeReady    uint8 = 0x9
	PlayerChangeNotReady uint8 = 0xa
	PlayerChangeLeave    uint8 = 0xb
)

// ClientVersion matches ygo::ClientVersion (4 bytes).
type ClientVersion struct {
	ClientMajor uint8
	ClientMinor uint8
	CoreMajor   uint8
	CoreMinor   uint8
}

// DefaultClientVersion returns the version compiled from third_party/edopro/gframe/config.h.
func DefaultClientVersion() ClientVersion {
	return ClientVersion{
		ClientMajor: ClientVersionMajor,
		ClientMinor: ClientVersionMinor,
		CoreMajor:   CoreVersionMajor,
		CoreMinor:   CoreVersionMinor,
	}
}

func (v ClientVersion) String() string {
	return fmt.Sprintf("client=%d.%d core=%d.%d", v.ClientMajor, v.ClientMinor, v.CoreMajor, v.CoreMinor)
}

// DeckSizeLimits matches DeckSizes::Sizes (4 bytes).
type DeckSizeLimits struct {
	Min uint16
	Max uint16
}

// DeckSizes matches ygo::DeckSizes (12 bytes).
type DeckSizes struct {
	Main  DeckSizeLimits
	Extra DeckSizeLimits
	Side  DeckSizeLimits
}

// HostInfo matches ygo::HostInfo (exact C++ struct size = 68 bytes with alignment padding).
type HostInfo struct {
	LFList             uint32
	Rule               uint8
	Mode               uint8
	DuelRule           uint8
	NoCheckDeckContent uint8
	NoShuffleDeck      uint8
	StartLP            uint32
	StartHand          uint8
	DrawCount          uint8
	TimeLimit          uint16
	DuelFlagHigh       uint32
	Handshake          uint32
	Version            ClientVersion
	Team1              int32
	Team2              int32
	BestOf             int32
	DuelFlagLow        uint32
	ForbiddenTypes     uint32
	ExtraRules         uint16
	Sizes              DeckSizes
}

// ClassicHostInfo matches the 32-byte HostInfo used by classic YGOPro servers.
// C alignment inserts three bytes before StartLP and two trailing bytes after ExtraRules.
type ClassicHostInfo struct {
	LFList             uint32
	Rule               uint8
	Mode               uint8
	DuelRule           uint8
	NoCheckDeckContent uint8
	NoShuffleDeck      uint8
	StartLP            uint32
	StartHand          uint8
	DrawCount          uint8
	TimeLimit          uint16
	DuelFlag           uint32
	ForbiddenTypes     uint32
	ExtraRules         uint16
}

func DefaultClassicHostInfo() ClassicHostInfo {
	return ClassicHostInfo{
		Rule:               5,
		NoCheckDeckContent: 1,
		StartLP:            8000,
		StartHand:          5,
		DrawCount:          1,
		TimeLimit:          240,
	}
}

// EncodeClassicHostInfo serializes the classic 32-byte HostInfo C structure.
func EncodeClassicHostInfo(h ClassicHostInfo) []byte {
	b := make([]byte, 32)
	binary.LittleEndian.PutUint32(b[0:4], h.LFList)
	b[4] = h.Rule
	b[5] = h.Mode
	b[6] = h.DuelRule
	b[7] = h.NoCheckDeckContent
	b[8] = h.NoShuffleDeck
	binary.LittleEndian.PutUint32(b[12:16], h.StartLP)
	b[16] = h.StartHand
	b[17] = h.DrawCount
	binary.LittleEndian.PutUint16(b[18:20], h.TimeLimit)
	binary.LittleEndian.PutUint32(b[20:24], h.DuelFlag)
	binary.LittleEndian.PutUint32(b[24:28], h.ForbiddenTypes)
	binary.LittleEndian.PutUint16(b[28:30], h.ExtraRules)
	return b
}

// EncodeJoinGameClassic emits the classic 48-byte CTOS_JOIN_GAME structure.
func EncodeJoinGameClassic(version uint16, gameID uint32, pass string) []byte {
	if version == 0 {
		version = 0x1360
	}
	b := make([]byte, 48)
	binary.LittleEndian.PutUint16(b[0:2], version)
	// bytes 2..3 are the structure's alignment padding.
	binary.LittleEndian.PutUint32(b[4:8], gameID)
	copy(b[8:48], EncodeUTF16Fixed(pass, 20))
	return b
}

// EncodeCreateGameClassic emits classic HostInfo followed by fixed UTF-16 name and password.
func EncodeCreateGameClassic(info ClassicHostInfo, name, pass string) []byte {
	b := make([]byte, 32+40+40)
	copy(b[:32], EncodeClassicHostInfo(info))
	copy(b[32:72], EncodeUTF16Fixed(name, 20))
	copy(b[72:112], EncodeUTF16Fixed(pass, 20))
	return b
}

// DefaultHostInfo returns standard MR5 1v1 HostInfo for CTOS_CREATE_GAME.
func DefaultHostInfo(ver ClientVersion) HostInfo {
	return HostInfo{
		LFList:             0,
		Rule:               5, // OCG/TCG
		Mode:               0, // Single
		DuelRule:           0,
		NoCheckDeckContent: 1,
		NoShuffleDeck:      0,
		StartLP:            8000,
		StartHand:          5,
		DrawCount:          1,
		TimeLimit:          240,
		DuelFlagHigh:       uint32(DuelModeMR5 >> 32),
		Handshake:          ServerHandshake,
		Version:            ver,
		Team1:              1,
		Team2:              1,
		BestOf:             1,
		DuelFlagLow:        uint32(DuelModeMR5 & 0xffffffff),
		ForbiddenTypes:     0,
		ExtraRules:         0,
		Sizes: DeckSizes{
			Main:  DeckSizeLimits{Min: 40, Max: 60},
			Extra: DeckSizeLimits{Min: 0, Max: 15},
			Side:  DeckSizeLimits{Min: 0, Max: 15},
		},
	}
}

// EncodeUTF16Fixed encodes s into a fixed UTF-16LE buffer of n uint16 units (2*n bytes), null-terminated.
func EncodeUTF16Fixed(s string, n int) []byte {
	out := make([]byte, n*2)
	if n <= 0 {
		return out
	}
	u16 := utf16.Encode([]rune(s))
	maxCopy := n - 1
	if len(u16) < maxCopy {
		maxCopy = len(u16)
	}
	for i := 0; i < maxCopy; i++ {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], u16[i])
	}
	return out
}

// EncodeChat encodes a CTOS_CHAT message as a null-terminated UTF-16LE payload (max 256 UTF-16 units).
func EncodeChat(msg string) []byte {
	u16 := utf16.Encode([]rune(msg))
	if len(u16) > 255 {
		u16 = u16[:255]
	}
	out := make([]byte, (len(u16)+1)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], v)
	}
	return out
}

// DecodeUTF16Fixed decodes a null-terminated UTF-16LE byte slice.
func DecodeUTF16Fixed(b []byte) string {
	n := len(b) / 2
	u16 := make([]uint16, 0, n)
	for i := 0; i < n; i++ {
		v := binary.LittleEndian.Uint16(b[i*2 : i*2+2])
		if v == 0 {
			break
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

// EncodeHostInfo serializes HostInfo matching exact 68-byte C++ struct layout in network.h.
func EncodeHostInfo(h HostInfo) []byte {
	b := make([]byte, 68)
	binary.LittleEndian.PutUint32(b[0:4], h.LFList)
	b[4] = h.Rule
	b[5] = h.Mode
	b[6] = h.DuelRule
	b[7] = h.NoCheckDeckContent
	b[8] = h.NoShuffleDeck
	// bytes 9..11: C++ 4-byte alignment padding for start_lp
	binary.LittleEndian.PutUint32(b[12:16], h.StartLP)
	b[16] = h.StartHand
	b[17] = h.DrawCount
	binary.LittleEndian.PutUint16(b[18:20], h.TimeLimit)
	binary.LittleEndian.PutUint32(b[20:24], h.DuelFlagHigh)
	binary.LittleEndian.PutUint32(b[24:28], h.Handshake)
	b[28] = h.Version.ClientMajor
	b[29] = h.Version.ClientMinor
	b[30] = h.Version.CoreMajor
	b[31] = h.Version.CoreMinor
	binary.LittleEndian.PutUint32(b[32:36], uint32(h.Team1))
	binary.LittleEndian.PutUint32(b[36:40], uint32(h.Team2))
	binary.LittleEndian.PutUint32(b[40:44], uint32(h.BestOf))
	binary.LittleEndian.PutUint32(b[44:48], h.DuelFlagLow)
	binary.LittleEndian.PutUint32(b[48:52], h.ForbiddenTypes)
	binary.LittleEndian.PutUint16(b[52:54], h.ExtraRules)
	binary.LittleEndian.PutUint16(b[54:56], h.Sizes.Main.Min)
	binary.LittleEndian.PutUint16(b[56:58], h.Sizes.Main.Max)
	binary.LittleEndian.PutUint16(b[58:60], h.Sizes.Extra.Min)
	binary.LittleEndian.PutUint16(b[60:62], h.Sizes.Extra.Max)
	binary.LittleEndian.PutUint16(b[62:64], h.Sizes.Side.Min)
	binary.LittleEndian.PutUint16(b[64:66], h.Sizes.Side.Max)
	// bytes 66..67: trailing struct alignment padding
	return b
}

// DecodeHostInfo deserializes a 68-byte HostInfo struct (e.g. from STOC_JOIN_GAME).
func DecodeHostInfo(b []byte) (HostInfo, error) {
	if len(b) < 68 {
		return HostInfo{}, fmt.Errorf("protocol: short HostInfo (%d bytes)", len(b))
	}
	return HostInfo{
		LFList:             binary.LittleEndian.Uint32(b[0:4]),
		Rule:               b[4],
		Mode:               b[5],
		DuelRule:           b[6],
		NoCheckDeckContent: b[7],
		NoShuffleDeck:      b[8],
		StartLP:            binary.LittleEndian.Uint32(b[12:16]),
		StartHand:          b[16],
		DrawCount:          b[17],
		TimeLimit:          binary.LittleEndian.Uint16(b[18:20]),
		DuelFlagHigh:       binary.LittleEndian.Uint32(b[20:24]),
		Handshake:          binary.LittleEndian.Uint32(b[24:28]),
		Version: ClientVersion{
			ClientMajor: b[28],
			ClientMinor: b[29],
			CoreMajor:   b[30],
			CoreMinor:   b[31],
		},
		Team1:          int32(binary.LittleEndian.Uint32(b[32:36])),
		Team2:          int32(binary.LittleEndian.Uint32(b[36:40])),
		BestOf:         int32(binary.LittleEndian.Uint32(b[40:44])),
		DuelFlagLow:    binary.LittleEndian.Uint32(b[44:48]),
		ForbiddenTypes: binary.LittleEndian.Uint32(b[48:52]),
		ExtraRules:     binary.LittleEndian.Uint16(b[52:54]),
		Sizes: DeckSizes{
			Main:  DeckSizeLimits{Min: binary.LittleEndian.Uint16(b[54:56]), Max: binary.LittleEndian.Uint16(b[56:58])},
			Extra: DeckSizeLimits{Min: binary.LittleEndian.Uint16(b[58:60]), Max: binary.LittleEndian.Uint16(b[60:62])},
			Side:  DeckSizeLimits{Min: binary.LittleEndian.Uint16(b[62:64]), Max: binary.LittleEndian.Uint16(b[64:66])},
		},
	}, nil
}

// EncodePlayerInfo encodes CTOS_PlayerInfo (40 bytes).
func EncodePlayerInfo(name string) []byte {
	return EncodeUTF16Fixed(name, 20)
}

// EncodeJoinGame encodes CTOS_JoinGame (exact 52 bytes with C++ padding at offset 2..3).
func EncodeJoinGame(version uint16, gameID uint32, pass string, ver2 ClientVersion) []byte {
	b := make([]byte, 52)
	binary.LittleEndian.PutUint16(b[0:2], version)
	// bytes 2..3: C++ alignment padding before uint32_t gameid
	binary.LittleEndian.PutUint32(b[4:8], gameID)
	copy(b[8:48], EncodeUTF16Fixed(pass, 20))
	b[48] = ver2.ClientMajor
	b[49] = ver2.ClientMinor
	b[50] = ver2.CoreMajor
	b[51] = ver2.CoreMinor
	return b
}

// EncodeCreateGame encodes CTOS_CreateGame (exact 348 bytes: HostInfo(68) + name(40) + pass(40) + notes(200)).
func EncodeCreateGame(info HostInfo, name, pass, notes string) []byte {
	b := make([]byte, 348)
	copy(b[0:68], EncodeHostInfo(info))
	copy(b[68:108], EncodeUTF16Fixed(name, 20))
	copy(b[108:148], EncodeUTF16Fixed(pass, 20))
	if len(notes) > 199 {
		notes = notes[:199]
	}
	copy(b[148:348], []byte(notes))
	return b
}

// EncodeUpdateDeck encodes CTOS_UPDATE_DECK payload matching menu_handler.cpp:
// [u32 len(main)+len(extra)][u32 len(side)][main...][extra...][side...].
func EncodeUpdateDeck(main, extra, side []uint32) []byte {
	total := len(main) + len(extra) + len(side)
	b := make([]byte, 8+total*4)
	binary.LittleEndian.PutUint32(b[0:4], uint32(len(main)+len(extra)))
	binary.LittleEndian.PutUint32(b[4:8], uint32(len(side)))
	off := 8
	for _, code := range main {
		binary.LittleEndian.PutUint32(b[off:off+4], code)
		off += 4
	}
	for _, code := range extra {
		binary.LittleEndian.PutUint32(b[off:off+4], code)
		off += 4
	}
	for _, code := range side {
		binary.LittleEndian.PutUint32(b[off:off+4], code)
		off += 4
	}
	return b
}

// EncodeHandResult encodes CTOS_HandResult (1=scissors, 2=rock, 3=paper).
func EncodeHandResult(res uint8) []byte {
	return []byte{res}
}

// EncodeTPResult encodes CTOS_TPResult (1=go first, 0=go second).
func EncodeTPResult(goFirst bool) []byte {
	if goFirst {
		return []byte{1}
	}
	return []byte{0}
}

// EncodeRematchResponse encodes CTOS_RematchResponse.
func EncodeRematchResponse(accept bool) []byte {
	if accept {
		return []byte{1}
	}
	return []byte{0}
}

// ErrorMsg is a decoded STOC_ERROR_MSG payload.
type ErrorMsg struct {
	Type          uint8
	Code          uint32
	DeckErrType   uint32
	DeckCurrent   uint32
	DeckMin       uint32
	DeckMax       uint32
	DeckCardCode  uint32
	ServerVersion *ClientVersion
}

func (e ErrorMsg) Describe() string {
	switch e.Type {
	case ErrTypeJoin:
		switch e.Code {
		case 0:
			return "JOINERROR: unable to join room (JERR_UNABLE)"
		case 1:
			return "JOINERROR: wrong room password (JERR_PASSWORD) — pass matching -pass"
		case 2:
			return "JOINERROR: connection refused by host (JERR_REFUSED)"
		default:
			return fmt.Sprintf("JOINERROR (code=%d)", e.Code)
		}
	case ErrTypeDeck:
		names := map[uint32]string{
			1: "LFLIST (banlist violation)", 2: "OCGONLY", 3: "TCGONLY",
			4: "UNKNOWNCARD", 5: "CARDCOUNT (>3 copies)", 6: "MAINCOUNT",
			7: "EXTRACOUNT", 8: "SIDECOUNT", 9: "FORBTYPE",
			10: "UNOFFICIALCARD", 11: "INVALIDSIZE", 12: "TOOMANYLEGENDS", 13: "TOOMANYSKILLS",
		}
		reason := names[e.DeckErrType]
		if reason == "" {
			reason = fmt.Sprintf("DERR_%d", e.DeckErrType)
		}
		return fmt.Sprintf("DECKERROR: %s (card=%d count=%d allowed=[%d..%d])",
			reason, e.DeckCardCode, e.DeckCurrent, e.DeckMin, e.DeckMax)
	case ErrTypeSide:
		return "SIDEERROR: invalid side deck swap"
	case ErrTypeVer:
		return fmt.Sprintf("VERERROR: server requires legacy version 0x%04x", e.Code)
	case ErrTypeVer2:
		if e.ServerVersion != nil {
			return fmt.Sprintf("VERERROR2: server requires %s", e.ServerVersion.String())
		}
		return "VERERROR2: version mismatch"
	default:
		return fmt.Sprintf("STOC_ERROR_MSG type=%d code=%d", e.Type, e.Code)
	}
}

// DecodeErrorMsg decodes STOC_ERROR_MSG including JoinError, DeckError, VerError, and VersionError (VERERROR2).
func DecodeErrorMsg(b []byte) (ErrorMsg, error) {
	if len(b) < 1 {
		return ErrorMsg{}, fmt.Errorf("protocol: empty STOC_ERROR_MSG")
	}
	em := ErrorMsg{Type: b[0]}
	switch b[0] {
	case ErrTypeVer2:
		// VersionError: u8 etype, 3 bytes padding, ClientVersion version (bytes 4..7)
		if len(b) >= 8 {
			v := ClientVersion{
				ClientMajor: b[4],
				ClientMinor: b[5],
				CoreMajor:   b[6],
				CoreMinor:   b[7],
			}
			em.ServerVersion = &v
		}
	case ErrTypeDeck:
		// DeckError (24 bytes): u8 etype, 3B pad, u32 type, u32 current, u32 min, u32 max, u32 code
		if len(b) >= 24 {
			em.DeckErrType = binary.LittleEndian.Uint32(b[4:8])
			em.DeckCurrent = binary.LittleEndian.Uint32(b[8:12])
			em.DeckMin = binary.LittleEndian.Uint32(b[12:16])
			em.DeckMax = binary.LittleEndian.Uint32(b[16:20])
			em.DeckCardCode = binary.LittleEndian.Uint32(b[20:24])
			em.Code = em.DeckCardCode
		} else if len(b) >= 8 {
			raw := binary.LittleEndian.Uint32(b[4:8])
			em.DeckErrType = raw >> 28
			em.DeckCardCode = raw & 0x0fffffff
			em.Code = raw
		}
	default:
		// STOC_ErrorMsg / JoinError: u8 etype + 3 bytes pad + u32 code/error at offset 4..7
		if len(b) >= 8 {
			em.Code = binary.LittleEndian.Uint32(b[4:8])
		} else if len(b) >= 5 {
			em.Code = binary.LittleEndian.Uint32(b[1:5])
		}
	}
	return em, nil
}

// TimeLimitMsg represents STOC_TimeLimit (4 bytes: u8 player, 1B pad, u16 left_time).
type TimeLimitMsg struct {
	Player   uint8
	LeftTime uint16
}

func DecodeTimeLimit(b []byte) (TimeLimitMsg, error) {
	if len(b) < 4 {
		return TimeLimitMsg{}, fmt.Errorf("protocol: short STOC_TIME_LIMIT (%d bytes)", len(b))
	}
	return TimeLimitMsg{
		Player:   b[0],
		LeftTime: binary.LittleEndian.Uint16(b[2:4]),
	}, nil
}

// WriteFrame writes one EDOPro TCP frame: [u16 packetLen = 1+len(payload)][u8 proto][payload].
func WriteFrame(w io.Writer, proto uint8, payload []byte) error {
	pktLen := 1 + len(payload)
	if pktLen > 0xffff {
		return fmt.Errorf("protocol: frame too large (%d bytes)", pktLen)
	}
	buf := make([]byte, 2+pktLen)
	binary.LittleEndian.PutUint16(buf[0:2], uint16(pktLen))
	buf[2] = proto
	copy(buf[3:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one EDOPro TCP frame: [u16 packetLen][u8 proto][payload[packetLen-1]].
func ReadFrame(r io.Reader) (proto uint8, payload []byte, err error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	pktLen := int(binary.LittleEndian.Uint16(hdr[:]))
	if pktLen == 0 {
		return 0, nil, nil
	}
	buf := make([]byte, pktLen)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return buf[0], buf[1:], nil
}
