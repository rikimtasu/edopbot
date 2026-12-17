package deckoptui

import (
	"archive/zip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	defaultArtSyncBaseURL = "https://images.ygoprodeck.com/images/cards"
	defaultArtSyncDelay   = 120 * time.Millisecond
	maxArtBlobBytes       = 4 << 20 // 4 MiB per card image
)

type zipArtEntry struct {
	archivePath string
	entryName   string
	file        *zip.File
}

// OfflineArtStore serves Yu-Gi-Oh! card artwork 100% offline from two local layers:
//  1. Indexed local pics/ directories and .zip/.ypk art archives (scanned once at startup).
//  2. Local SQLite artwork database (e.g. ./data/card_art.db) for portable single-file storage.
//
// Zero network calls occur during normal browsing; SyncDeckArt is strictly user-triggered.
type OfflineArtStore struct {
	mu         sync.RWMutex
	fileIndex  map[uint32]string
	zipIndex   map[uint32]zipArtEntry
	zipReaders map[string]*zip.ReadCloser
	dbPath     string
	db         *sql.DB
	dbCodes    map[uint32]struct{}

	syncBaseURL string
	syncDelay   time.Duration
	httpClient  *http.Client
}

// DefaultLocalPicsDirs returns deduplicated local candidate pics/ directories (including
// EDOPro defaults if present on disk).
func DefaultLocalPicsDirs(picsDir, cdbPath string) []string {
	var raw []string
	if p := strings.TrimSpace(picsDir); p != "" {
		raw = append(raw, p)
	}
	raw = append(raw, "./pics", "./data/pics")
	if cdb := strings.TrimSpace(cdbPath); cdb != "" {
		raw = append(raw, filepath.Join(filepath.Dir(cdb), "pics"))
	}
	if envPics := strings.TrimSpace(os.Getenv("EDOPRO_PICS_DIR")); envPics != "" {
		raw = append(raw, envPics)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		raw = append(raw,
			filepath.Join(home, "ProjectIgnis", "pics"),
			filepath.Join(home, "EDOPro", "pics"),
		)
	}
	if runtime.GOOS == "windows" {
		raw = append(raw, `C:\ProjectIgnis\pics`)
	}

	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, d := range raw {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		clean := filepath.Clean(d)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, clean)
	}
	return out
}

// NewOfflineArtStore initializes an OfflineArtStore, indexing any existing local pics/ folders
// or .zip/.ypk archives once into memory and opening artDBPath (if non-empty) as a SQLite store.
func NewOfflineArtStore(artDBPath string, picsDirs ...string) (*OfflineArtStore, error) {
	s := &OfflineArtStore{
		fileIndex:   make(map[uint32]string),
		zipIndex:    make(map[uint32]zipArtEntry),
		zipReaders:  make(map[string]*zip.ReadCloser),
		dbPath:      strings.TrimSpace(artDBPath),
		dbCodes:     make(map[uint32]struct{}),
		syncBaseURL: defaultArtSyncBaseURL,
		syncDelay:   defaultArtSyncDelay,
		httpClient:  &http.Client{Timeout: 15 * time.Second},
	}

	for _, dir := range picsDirs {
		s.indexSource(dir)
	}

	if s.dbPath != "" {
		if err := s.openDBLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// DBPath returns the configured SQLite card_art.db path (may be empty if disabled).
func (s *OfflineArtStore) DBPath() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dbPath
}

// Close releases the underlying SQLite connection and all cached .zip/.ypk readers.
func (s *OfflineArtStore) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var firstErr error
	for path, zr := range s.zipReaders {
		if zr != nil {
			if err := zr.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		delete(s.zipReaders, path)
	}
	clear(s.zipIndex)
	if s.db != nil {
		if err := s.db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.db = nil
	}
	return firstErr
}

func (s *OfflineArtStore) openDBLocked() error {
	if s.db != nil {
		return nil
	}
	if s.dbPath == "" {
		return errors.New("art database path not configured")
	}
	if dir := filepath.Dir(s.dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create art db dir: %w", err)
		}
	}
	dsn := s.dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("open card_art.db: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS card_art (
		code INTEGER PRIMARY KEY,
		mime TEXT NOT NULL,
		data BLOB NOT NULL
	);`); err != nil {
		_ = db.Close()
		return fmt.Errorf("init card_art table: %w", err)
	}

	rows, err := db.Query(`SELECT code FROM card_art;`)
	if err != nil {
		_ = db.Close()
		return fmt.Errorf("scan card_art codes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var code uint32
		if err := rows.Scan(&code); err == nil && code > 0 {
			s.dbCodes[code] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		_ = db.Close()
		return err
	}
	s.db = db
	return nil
}

func (s *OfflineArtStore) indexSource(path string) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	st, err := os.Stat(path)
	if err != nil {
		return
	}
	if !st.IsDir() {
		ext := strings.ToLower(filepath.Ext(path))
		if ext == ".zip" || ext == ".ypk" {
			s.indexZipArchive(path)
		}
		return
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(path, name)
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		switch ext {
		case ".jpg", ".jpeg", ".png", ".webp":
			code := parseArtCodeFromFilename(name)
			if code > 0 {
				if _, exists := s.fileIndex[code]; !exists {
					s.fileIndex[code] = full
				}
			}
		case ".zip", ".ypk":
			s.indexZipArchive(full)
		}
	}
}

func (s *OfflineArtStore) indexZipArchive(archivePath string) {
	cleanPath := filepath.Clean(archivePath)
	if _, alreadyOpen := s.zipReaders[cleanPath]; alreadyOpen {
		return
	}
	zr, err := zip.OpenReader(cleanPath)
	if err != nil {
		return
	}

	indexed := 0
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(f.Name)
		if !isSupportedArtExt(filepath.Ext(base)) {
			continue
		}
		code := parseArtCodeFromFilename(base)
		if code == 0 {
			continue
		}
		if _, exists := s.zipIndex[code]; !exists {
			s.zipIndex[code] = zipArtEntry{
				archivePath: cleanPath,
				entryName:   f.Name,
				file:        f,
			}
			indexed++
		}
	}
	if indexed == 0 {
		_ = zr.Close()
		return
	}
	s.zipReaders[cleanPath] = zr
}

// Has reports in O(1) memory whether offline artwork is available for code.
func (s *OfflineArtStore) Has(code uint32) bool {
	if s == nil || code == 0 {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, ok := s.fileIndex[code]; ok {
		return true
	}
	if _, ok := s.zipIndex[code]; ok {
		return true
	}
	_, ok := s.dbCodes[code]
	return ok
}

// Count returns the deduplicated count of unique cards with locally available artwork.
func (s *OfflineArtStore) Count() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.fileIndex) == 0 && len(s.zipIndex) == 0 {
		return len(s.dbCodes)
	}
	if len(s.zipIndex) == 0 && len(s.dbCodes) == 0 {
		return len(s.fileIndex)
	}
	union := make(map[uint32]struct{}, len(s.fileIndex)+len(s.zipIndex)+len(s.dbCodes))
	for c := range s.fileIndex {
		union[c] = struct{}{}
	}
	for c := range s.zipIndex {
		union[c] = struct{}{}
	}
	for c := range s.dbCodes {
		union[c] = struct{}{}
	}
	return len(union)
}

// Get retrieves artwork bytes, MIME type, and strong ETag from Layer 1 (pics/ + zip/ypk)
// then Layer 2 (SQLite card_art.db).
func (s *OfflineArtStore) Get(code uint32) (data []byte, mime string, etag string, ok bool) {
	if s == nil || code == 0 {
		return nil, "", "", false
	}

	s.mu.RLock()
	filePath, hasFile := s.fileIndex[code]
	_, hasZip := s.zipIndex[code]
	_, hasDB := s.dbCodes[code]
	db := s.db
	s.mu.RUnlock()

	// Layer 1a: indexed local pics/ file
	if hasFile {
		if raw, err := readBoundedArtFile(filePath); err == nil && len(raw) > 0 {
			m := artMimeFromExt(filepath.Ext(filePath), raw)
			return raw, m, computeArtETag(code, raw), true
		}
	}

	// Layer 1b: cached .zip / .ypk archive entry (hold RLock while reading cached *zip.File)
	if hasZip {
		s.mu.RLock()
		curEnt, stillPresent := s.zipIndex[code]
		var raw []byte
		var err error
		if stillPresent && curEnt.file != nil {
			raw, err = readCachedZipFile(curEnt.file)
		} else {
			err = os.ErrNotExist
		}
		s.mu.RUnlock()
		if err == nil && len(raw) > 0 {
			m := artMimeFromExt(filepath.Ext(curEnt.entryName), raw)
			return raw, m, computeArtETag(code, raw), true
		}
	}

	// Layer 2: local SQLite card_art.db
	if hasDB && db != nil {
		var dbMime string
		var blob []byte
		if err := db.QueryRow(`SELECT mime, data FROM card_art WHERE code = ?;`, code).Scan(&dbMime, &blob); err == nil && len(blob) > 0 {
			if dbMime == "" {
				dbMime = http.DetectContentType(blob)
			}
			return blob, dbMime, computeArtETag(code, blob), true
		}
	}
	return nil, "", "", false
}

// Put stores one card's artwork blob into card_art.db.
func (s *OfflineArtStore) Put(code uint32, mime string, data []byte) error {
	if s == nil || code == 0 || len(data) == 0 {
		return errors.New("invalid card art entry")
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.openDBLocked(); err != nil {
		return err
	}
	if _, err := s.db.Exec(
		`INSERT OR REPLACE INTO card_art (code, mime, data) VALUES (?, ?, ?);`,
		code, mime, data,
	); err != nil {
		return err
	}
	s.dbCodes[code] = struct{}{}
	return nil
}

// ImportDir packs all valid card artwork files (and .zip/.ypk art archives) from a local directory
// into card_art.db in a single SQLite transaction.
func (s *OfflineArtStore) ImportDir(dir string) (imported int, skipped int, err error) {
	if s == nil {
		return 0, 0, errors.New("art store unavailable")
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return 0, 0, errors.New("pics directory path is required")
	}
	st, statErr := os.Stat(dir)
	if statErr != nil {
		return 0, 0, fmt.Errorf("stat %q: %w", dir, statErr)
	}

	s.mu.Lock()
	if err := s.openDBLocked(); err != nil {
		s.mu.Unlock()
		return 0, 0, err
	}
	db := s.db
	s.mu.Unlock()

	tx, err := db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO card_art (code, mime, data) VALUES (?, ?, ?);`)
	if err != nil {
		return 0, 0, err
	}
	defer stmt.Close()

	var addedCodes []uint32
	insertOne := func(code uint32, ext string, raw []byte) error {
		if code == 0 || len(raw) == 0 || len(raw) > maxArtBlobBytes {
			skipped++
			return nil
		}
		if !strings.HasPrefix(http.DetectContentType(raw), "image/") {
			skipped++
			return nil
		}
		mime := artMimeFromExt(ext, raw)
		if _, execErr := stmt.Exec(code, mime, raw); execErr != nil {
			return execErr
		}
		addedCodes = append(addedCodes, code)
		imported++
		return nil
	}

	importArchive := func(archivePath string) error {
		zr, zerr := zip.OpenReader(archivePath)
		if zerr != nil {
			skipped++
			return nil
		}
		defer zr.Close()
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			base := filepath.Base(f.Name)
			ext := filepath.Ext(base)
			if !isSupportedArtExt(ext) {
				continue
			}
			code := parseArtCodeFromFilename(base)
			if code == 0 {
				skipped++
				continue
			}
			rc, rerr := f.Open()
			if rerr != nil {
				skipped++
				continue
			}
			raw, rerr := io.ReadAll(io.LimitReader(rc, maxArtBlobBytes+1))
			_ = rc.Close()
			if rerr != nil || len(raw) > maxArtBlobBytes {
				skipped++
				continue
			}
			if ierr := insertOne(code, ext, raw); ierr != nil {
				return ierr
			}
		}
		return nil
	}

	if !st.IsDir() {
		ext := strings.ToLower(filepath.Ext(dir))
		if ext == ".zip" || ext == ".ypk" {
			if err = importArchive(dir); err != nil {
				return 0, skipped, err
			}
		} else {
			return 0, 0, fmt.Errorf("%q is not a directory or .zip/.ypk archive", dir)
		}
	} else {
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			err = rerr
			return 0, 0, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			full := filepath.Join(dir, name)
			ext := strings.ToLower(filepath.Ext(name))
			if ext == ".zip" || ext == ".ypk" {
				if err = importArchive(full); err != nil {
					return 0, skipped, err
				}
				continue
			}
			if !isSupportedArtExt(ext) {
				continue
			}
			code := parseArtCodeFromFilename(name)
			if code == 0 {
				skipped++
				continue
			}
			raw, readErr := readBoundedArtFile(full)
			if readErr != nil || len(raw) == 0 || len(raw) > maxArtBlobBytes {
				skipped++
				continue
			}
			if err = insertOne(code, ext, raw); err != nil {
				return 0, skipped, err
			}
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, skipped, err
	}

	s.mu.Lock()
	for _, code := range addedCodes {
		s.dbCodes[code] = struct{}{}
	}
	s.mu.Unlock()
	return imported, skipped, nil
}

// SyncDeckArt explicitly fetches missing artwork for the given card codes from YGOProDeck
// into card_art.db using a rate-limited worker. It is ONLY called on explicit user action.
func (s *OfflineArtStore) SyncDeckArt(ctx context.Context, codes []uint32) (synced int, skipped int, failed int, err error) {
	if s == nil {
		return 0, 0, 0, errors.New("art store unavailable")
	}
	s.mu.Lock()
	if err := s.openDBLocked(); err != nil {
		s.mu.Unlock()
		return 0, 0, 0, err
	}
	baseURL := strings.TrimRight(s.syncBaseURL, "/")
	delay := s.syncDelay
	client := s.httpClient
	s.mu.Unlock()

	if baseURL == "" {
		baseURL = defaultArtSyncBaseURL
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}

	seen := make(map[uint32]bool, len(codes))
	missing := make([]uint32, 0, len(codes))
	for _, code := range codes {
		if code == 0 || seen[code] {
			continue
		}
		seen[code] = true
		if s.Has(code) {
			skipped++
			continue
		}
		missing = append(missing, code)
	}
	if len(missing) == 0 {
		return 0, skipped, 0, nil
	}

	var ticker *time.Ticker
	if delay > 0 {
		ticker = time.NewTicker(delay)
		defer ticker.Stop()
	}

	for i, code := range missing {
		if ctx.Err() != nil {
			return synced, skipped, failed, ctx.Err()
		}
		if i > 0 && ticker != nil {
			select {
			case <-ctx.Done():
				return synced, skipped, failed, ctx.Err()
			case <-ticker.C:
			}
		}

		url := fmt.Sprintf("%s/%d.jpg", baseURL, code)
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if rerr != nil {
			failed++
			continue
		}
		req.Header.Set("User-Agent", "EDOPBot/1.0")

		resp, herr := client.Do(req)
		if herr != nil {
			failed++
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxArtBlobBytes+1))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || rerr != nil || len(raw) == 0 || len(raw) > maxArtBlobBytes {
			failed++
			continue
		}
		mime := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
		if !strings.HasPrefix(strings.ToLower(mime), "image/") {
			mime = http.DetectContentType(raw)
		}
		if !strings.HasPrefix(strings.ToLower(mime), "image/") {
			failed++
			continue
		}
		if perr := s.Put(code, mime, raw); perr != nil {
			failed++
			continue
		}
		synced++
	}
	return synced, skipped, failed, nil
}

func readBoundedArtFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxArtBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxArtBlobBytes {
		return nil, fmt.Errorf("art file exceeds %d byte limit", maxArtBlobBytes)
	}
	return raw, nil
}

func readCachedZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxArtBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxArtBlobBytes {
		return nil, fmt.Errorf("art archive entry exceeds %d byte limit", maxArtBlobBytes)
	}
	return raw, nil
}

func isSupportedArtExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	default:
		return false
	}
}

func parseArtCodeFromFilename(name string) uint32 {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	if base == "" {
		return 0
	}
	v, err := strconv.ParseUint(base, 10, 32)
	if err != nil || v == 0 {
		return 0
	}
	return uint32(v)
}

func artMimeFromExt(ext string, data []byte) string {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	default:
		if len(data) > 0 {
			return http.DetectContentType(data)
		}
		return "application/octet-stream"
	}
}

func computeArtETag(code uint32, data []byte) string {
	h := fnv.New64a()
	_, _ = h.Write(data)
	return fmt.Sprintf("\"%d-%d-%016x\"", code, len(data), h.Sum64())
}
