package replay

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"unicode/utf16"

	"edopbot/internal/protocol"
)

// YRPXMeta configures the EDOPro .yrpX replay header and preamble metadata.
type YRPXMeta struct {
	Player0   string
	Player1   string
	DuelFlags uint64
	Seed      [4]uint64
	Timestamp uint32
}

func encodeUTF16Name40(name string) [40]byte {
	var out [40]byte
	units := utf16.Encode([]rune(name))
	// EDOPro reads 20 uint16 units (40 bytes) with a trailing NUL terminator.
	if len(units) > 19 {
		units = units[:19]
	}
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], u)
	}
	return out
}

// WriteYRPXWithMeta writes an uncompressed EDOPro-compatible .yrpX replay file
// including the ExtendedReplayHeader, UTF-16LE player names, 64-bit duel flags,
// and all resolved ocgcore message packets.
func WriteYRPXWithMeta(path string, meta YRPXMeta, packets []Packet) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	p0 := meta.Player0
	if p0 == "" {
		p0 = "EDOPBot-0"
	}
	p1 := meta.Player1
	if p1 == "" {
		p1 = "EDOPBot-1"
	}
	duelFlags := meta.DuelFlags
	if duelFlags == 0 {
		duelFlags = protocol.DuelModeMR5
	}

	var body bytes.Buffer
	// 1. EDOPro ParseNames() preamble with REPLAY_NEWREPLAY:
	//    home_count (u32=1), player0 (40B UTF-16LE), opposing_count (u32=1), player1 (40B UTF-16LE)
	_ = binary.Write(&body, binary.LittleEndian, uint32(1))
	n0 := encodeUTF16Name40(p0)
	body.Write(n0[:])
	_ = binary.Write(&body, binary.LittleEndian, uint32(1))
	n1 := encodeUTF16Name40(p1)
	body.Write(n1[:])

	// 2. EDOPro ParseParams() preamble with REPLAY_64BIT_DUELFLAG:
	//    duel_flags (u64)
	_ = binary.Write(&body, binary.LittleEndian, duelFlags)

	// 3. EDOPro ParseStream() packets:
	//    message (u8), length (u32), data (length bytes)
	for _, p := range packets {
		body.WriteByte(p.Message)
		_ = binary.Write(&body, binary.LittleEndian, uint32(len(p.Body)))
		body.Write(p.Body)
	}

	const flags = ReplayFlagLua64 | ReplayFlagNewReplay | ReplayFlag64BitDuelFlag | ReplayFlagExtendedHeader
	hdr := make([]byte, extendedHeaderSize)
	binary.LittleEndian.PutUint32(hdr[0:4], ReplayIDYRPX)
	binary.LittleEndian.PutUint32(hdr[4:8], 0x1360) // EDOPro client version
	binary.LittleEndian.PutUint32(hdr[8:12], flags)
	binary.LittleEndian.PutUint32(hdr[12:16], meta.Timestamp)
	binary.LittleEndian.PutUint32(hdr[16:20], uint32(body.Len()))
	binary.LittleEndian.PutUint64(hdr[32:40], 1) // header_version = 1
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint64(hdr[40+i*8:48+i*8], meta.Seed[i])
	}
	out := make([]byte, 0, len(hdr)+body.Len())
	out = append(out, hdr...)
	out = append(out, body.Bytes()...)

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, out, 0o644)
	}
	return nil
}

// WriteYRPX writes an uncompressed EDOPro .yrpX replay file with default player names.
func WriteYRPX(path string, packets []Packet, seed [4]uint64, timestamp uint32) error {
	return WriteYRPXWithMeta(path, YRPXMeta{
		Seed:      seed,
		Timestamp: timestamp,
	}, packets)
}
