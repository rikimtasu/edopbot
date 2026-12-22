package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var luaSources = []string{
	"lapi.c",
	"lauxlib.c",
	"lbaselib.c",
	"lcode.c",
	"lctype.c",
	"ldebug.c",
	"ldo.c",
	"ldump.c",
	"lfunc.c",
	"lgc.c",
	"liolib.c",
	"llex.c",
	"lmathlib.c",
	"lmem.c",
	"lobject.c",
	"lopcodes.c",
	"lparser.c",
	"lstate.c",
	"lstring.c",
	"lstrlib.c",
	"ltable.c",
	"ltablib.c",
	"ltm.c",
	"lundump.c",
	"lvm.c",
	"lzio.c",
}

var ocgSources = []string{
	"card.cpp",
	"duel.cpp",
	"effect.cpp",
	"field.cpp",
	"interpreter.cpp",
	"libcard.cpp",
	"libdebug.cpp",
	"libduel.cpp",
	"libeffect.cpp",
	"libgroup.cpp",
	"ocgapi.cpp",
	"operations.cpp",
	"playerop.cpp",
	"processor.cpp",
	"processor_visit.cpp",
	"scriptlib.cpp",
}

type compileTask struct {
	src               string
	obj               string
	args              []string
	dependencyModTime time.Time
}

func main() {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		fatalf("cannot determine script path")
	}
	root := filepath.Dir(filepath.Dir(thisFile))

	ygoproDir := filepath.Join(root, "third_party", "ygopro-core")
	luaSrcDir := filepath.Join(ygoproDir, "lua", "src")
	luaCustomize := filepath.Join(ygoproDir, "lua", "luaconf-customize.h")
	libDir := filepath.Join(root, "internal", "ocgcore", "lib")
	objDir := filepath.Join(libDir, "obj")
	outLib := filepath.Join(libDir, "libocgcore.a")

	luaDependencyModTime, err := newestHeaderModTime(luaSrcDir, luaCustomize)
	if err != nil {
		fatalf("scan Lua headers: %v", err)
	}
	ocgDependencyModTime, err := newestHeaderModTime(ygoproDir, luaSrcDir)
	if err != nil {
		fatalf("scan ocgcore headers: %v", err)
	}

	if err := os.MkdirAll(objDir, 0o755); err != nil {
		fatalf("mkdir objDir: %v", err)
	}

	cxx := os.Getenv("CXX")
	if cxx == "" {
		cxx = "g++"
	}
	ar := os.Getenv("AR")
	if ar == "" {
		ar = "ar"
	}

	var tasks []compileTask
	var objs []string

	var picFlag []string
	if runtime.GOOS != "windows" {
		picFlag = []string{"-fPIC"}
	}

	for _, name := range luaSources {
		src := filepath.Join(luaSrcDir, name)
		obj := filepath.Join(objDir, "lua_"+name+".o")
		objs = append(objs, obj)
		args := append([]string{
			"-x", "c++",
			"-std=c++17",
			"-O3",
			"-DNDEBUG",
			"-w",
		}, picFlag...)
		args = append(args,
			"-I", luaSrcDir,
			"-include", luaCustomize,
			"-c", src,
			"-o", obj,
		)
		tasks = append(tasks, compileTask{
			src:               src,
			obj:               obj,
			dependencyModTime: luaDependencyModTime,
			args:              args,
		})
	}

	for _, name := range ocgSources {
		src := filepath.Join(ygoproDir, name)
		obj := filepath.Join(objDir, "ocg_"+name+".o")
		objs = append(objs, obj)
		args := append([]string{
			"-std=c++17",
			"-O3",
			"-DNDEBUG",
			"-fno-rtti",
			"-Wall",
			"-Wextra",
		}, picFlag...)
		args = append(args,
			"-I", ygoproDir,
			"-I", luaSrcDir,
			"-c", src,
			"-o", obj,
		)
		tasks = append(tasks, compileTask{
			src:               src,
			obj:               obj,
			dependencyModTime: ocgDependencyModTime,
			args:              args,
		})
	}

	workers := runtime.NumCPU()
	if workers < 1 {
		workers = 1
	}

	taskCh := make(chan compileTask, len(tasks))
	for _, t := range tasks {
		taskCh <- t
	}
	close(taskCh)

	var failed atomic.Bool
	var errMu sync.Mutex
	var firstErr error

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range taskCh {
				if failed.Load() {
					return
				}
				if !needsRebuild(t.src, t.obj, t.dependencyModTime) {
					continue
				}
				cmd := exec.Command(cxx, t.args...)
				var out bytes.Buffer
				cmd.Stdout = &out
				cmd.Stderr = &out
				if err := cmd.Run(); err != nil {
					failed.Store(true)
					errMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("compile %s: %w\n%s", t.src, err, out.String())
					}
					errMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()

	if firstErr != nil {
		fatalf("%v", firstErr)
	}

	if err := os.Remove(outLib); err != nil && !os.IsNotExist(err) {
		fatalf("remove old archive %s: %v", outLib, err)
	}
	arArgs := append([]string{"rcs", outLib}, objs...)
	cmd := exec.Command(ar, arArgs...)
	if out, err := cmd.CombinedOutput(); err != nil {
		fatalf("ar rcs: %v\n%s", err, string(out))
	}

	info, err := os.Stat(outLib)
	if err != nil {
		fatalf("stat %s: %v", outLib, err)
	}
	fmt.Printf("Built %s (%d bytes, %d objects)\n", outLib, info.Size(), len(objs))
}

func needsRebuild(src, obj string, dependencyModTime time.Time) bool {
	sInfo, err := os.Stat(src)
	if err != nil {
		return true
	}
	oInfo, err := os.Stat(obj)
	if err != nil {
		return true
	}
	return sInfo.ModTime().After(oInfo.ModTime()) || dependencyModTime.After(oInfo.ModTime())
}

func newestHeaderModTime(roots ...string) (time.Time, error) {
	var newest time.Time
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				// Directory timestamps catch header additions, removals, and renames.
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if info.ModTime().After(newest) {
					newest = info.ModTime()
				}
				return nil
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".h", ".hh", ".hpp", ".hxx", ".inc", ".inl":
				info, err := entry.Info()
				if err != nil {
					return err
				}
				if info.ModTime().After(newest) {
					newest = info.ModTime()
				}
			}
			return nil
		})
		if err != nil {
			return time.Time{}, fmt.Errorf("%s: %w", root, err)
		}
	}
	return newest, nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
