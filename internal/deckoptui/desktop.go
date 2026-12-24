package deckoptui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"edopbot/internal/botrunner"
	"github.com/egoist/mygo"
	mygoprotocol "github.com/egoist/mygo/protocol"
)

// RunDesktopApp launches the 100% offline EDOPBot Deck Builder & Optimizer inside a native
// desktop GUI window powered by github.com/egoist/mygo (WebView2 on Windows, WKWebView on macOS,
// WebKitGTK on Linux) with in-process custom protocol serving and native OS file dialogs & menus.
func RunDesktopApp(cfg Config) error {
	var (
		winMu   sync.RWMutex
		mainWin *mygo.Window
	)
	getWin := func() *mygo.Window {
		winMu.RLock()
		defer winMu.RUnlock()
		return mainWin
	}

	defaultDeckDir := "./decks"
	if cfg.DefaultDeckPath != "" {
		defaultDeckDir = filepath.Dir(cfg.DefaultDeckPath)
	}
	if abs, err := filepath.Abs(defaultDeckDir); err == nil {
		defaultDeckDir = abs
	}

	if cfg.BotRunner == nil {
		cfg.BotRunner = botrunner.NewRunner()
	}
	defer cfg.BotRunner.Stop()

	cfg.NativeDesktop = true
	cfg.OpenYDKDialog = func() (string, string, error) {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      getWin(),
			Title:       "Open YGOPro / EDOPro Deck (.ydk)",
			DefaultPath: defaultDeckDir,
			Filters: []mygo.FileFilter{
				{Name: "YGOPro / EDOPro Deck (*.ydk)", Extensions: []string{"ydk"}},
				{Name: "All Files", Extensions: []string{"*"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return "", "", err
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			return "", "", err
		}
		return paths[0], string(raw), nil
	}
	cfg.SaveYDKDialog = func(defaultName, content string) (string, error) {
		name := strings.TrimSpace(defaultName)
		if name == "" {
			name = "deck"
		}
		if !strings.HasSuffix(strings.ToLower(name), ".ydk") {
			name += ".ydk"
		}
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      getWin(),
			Title:       "Save YGOPro / EDOPro Deck (.ydk)",
			DefaultPath: filepath.Join(defaultDeckDir, name),
			Filters: []mygo.FileFilter{
				{Name: "YGOPro / EDOPro Deck (*.ydk)", Extensions: []string{"ydk"}},
			},
		})
		if err != nil || path == "" {
			return "", err
		}
		if !strings.HasSuffix(strings.ToLower(path), ".ydk") {
			path += ".ydk"
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return "", err
		}
		return path, nil
	}

	handler := NewHandler(cfg)
	if err := mygoprotocol.Handle("edopbot", handler); err != nil {
		return fmt.Errorf("mygo protocol handle: %w", err)
	}

	evalOnWin := func(w *mygo.Window, js string) {
		if w == nil {
			w = getWin()
		}
		if w == nil {
			return
		}
		go func() {
			_, _ = w.Page().Eval(js)
		}()
	}

	menu := mygo.NewMenu([]*mygo.MenuItem{
		{
			Label: "File",
			Submenu: []*mygo.MenuItem{
				{
					Label:       "New Empty Deck",
					Accelerator: "CmdOrCtrl+N",
					Click:       func(_ *mygo.MenuItem, w *mygo.Window) { evalOnWin(w, "window.newEmptyDeck && window.newEmptyDeck()") },
				},
				{
					Label:       "Open .ydk...",
					Accelerator: "CmdOrCtrl+O",
					Click:       func(_ *mygo.MenuItem, w *mygo.Window) { evalOnWin(w, "window.openYDKNative && window.openYDKNative()") },
				},
				{
					Label:       "Save .ydk...",
					Accelerator: "CmdOrCtrl+S",
					Click:       func(_ *mygo.MenuItem, w *mygo.Window) { evalOnWin(w, "window.saveYDKNative && window.saveYDKNative()") },
				},
				mygo.Separator(),
				{
					Label:       "Quit",
					Accelerator: "CmdOrCtrl+Q",
					Click:       func(_ *mygo.MenuItem, _ *mygo.Window) { mygo.App.Quit() },
				},
			},
		},
		{
			Label: "Edit",
			Submenu: []*mygo.MenuItem{
				{
					Label:       "Undo Deck Change",
					Accelerator: "CmdOrCtrl+Z",
					Click:       func(_ *mygo.MenuItem, w *mygo.Window) { evalOnWin(w, "window.undoDeck && window.undoDeck()") },
				},
				{
					Label:       "Redo Deck Change",
					Accelerator: "CmdOrCtrl+Y",
					Click:       func(_ *mygo.MenuItem, w *mygo.Window) { evalOnWin(w, "window.redoDeck && window.redoDeck()") },
				},
				mygo.Separator(),
				{Role: mygo.RoleCut},
				{Role: mygo.RoleCopy},
				{Role: mygo.RolePaste},
				{Role: mygo.RoleSelectAll},
			},
		},
		{
			Label: "View",
			Submenu: []*mygo.MenuItem{
				{Role: mygo.RoleReload},
				mygo.Separator(),
				{Role: mygo.RoleZoomIn},
				{Role: mygo.RoleZoomOut},
				{Role: mygo.RoleResetZoom},
				mygo.Separator(),
				{Role: mygo.RoleToggleDevTools},
			},
		},
	})
	mygo.App.SetMenu(menu)

	mygo.App.WhenReady(func() {
		w := mygo.NewWindow(mygo.WindowOptions{
			Title:           "EDOPBot — Offline Deck Builder & Optimizer",
			URL:             "edopbot://localhost/",
			Width:           1440,
			Height:          900,
			MinWidth:        1024,
			MinHeight:       640,
			BackgroundColor: "#181825",
			StateKey:        "edopbot_deckbuilder",
		})
		winMu.Lock()
		mainWin = w
		winMu.Unlock()
		w.OnClosed(func() {
			cfg.BotRunner.Stop()
			mygo.App.Quit()
		})
	})

	return mygo.App.Run()
}
