package ocgcore

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"time"
)

// JobFunc executes on an OS-locked worker thread with access to the shared read-only Env.
// Any Duel created inside JobFunc must be closed before JobFunc returns.
type JobFunc func(ctx context.Context, env *Env) error

type poolTask struct {
	ctx  context.Context
	fn   JobFunc
	done chan error
}

// WorkerPool runs a fixed number of runtime.LockOSThread() goroutines over a shared Env.
type WorkerPool struct {
	env       *Env
	size      int
	tasks     chan poolTask
	quit      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	mu        sync.RWMutex
	closed    bool
}

// NewWorkerPool starts numWorkers OS-locked worker goroutines (defaults to runtime.NumCPU()).
func NewWorkerPool(env *Env, numWorkers int) (*WorkerPool, error) {
	if !env.isValid() {
		return nil, errors.New("ocgcore: nil Env")
	}
	if numWorkers <= 0 {
		numWorkers = runtime.NumCPU()
		if numWorkers < 1 {
			numWorkers = 1
		}
	}
	p := &WorkerPool{
		env:   env,
		size:  numWorkers,
		tasks: make(chan poolTask, numWorkers*4),
		quit:  make(chan struct{}),
	}
	p.wg.Add(numWorkers)
	for i := 0; i < numWorkers; i++ {
		go p.worker()
	}
	return p, nil
}

// Size returns the number of OS-locked worker goroutines in the pool.
func (p *WorkerPool) Size() int {
	if p == nil {
		return 0
	}
	return p.size
}

// Core reports which simulation core backs this worker pool.
func (p *WorkerPool) Core() CoreKind {
	if p == nil || p.env == nil {
		return ""
	}
	return p.env.core
}

func (p *WorkerPool) worker() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer p.wg.Done()

	for {
		select {
		case <-p.quit:
			return
		case task, ok := <-p.tasks:
			if !ok {
				return
			}
			if err := task.ctx.Err(); err != nil {
				task.done <- err
				continue
			}
			task.done <- task.fn(task.ctx, p.env)
		}
	}
}

// Submit enqueues a job and waits for completion or ctx cancellation.
func (p *WorkerPool) Submit(ctx context.Context, fn JobFunc) error {
	if fn == nil {
		return errors.New("ocgcore: nil job function")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	p.mu.RLock()
	if p.closed {
		p.mu.RUnlock()
		return errors.New("ocgcore: worker pool closed")
	}

	done := make(chan error, 1)
	task := poolTask{ctx: ctx, fn: fn, done: done}

	select {
	case <-ctx.Done():
		p.mu.RUnlock()
		return ctx.Err()
	case <-p.quit:
		p.mu.RUnlock()
		return errors.New("ocgcore: worker pool closed")
	case p.tasks <- task:
		p.mu.RUnlock()
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.quit:
		return errors.New("ocgcore: worker pool closed")
	case err := <-done:
		return err
	}
}

// RunParallel executes count indexed tasks concurrently across the worker pool.
func (p *WorkerPool) RunParallel(ctx context.Context, count int, fn func(ctx context.Context, env *Env, idx int) error) error {
	if count <= 0 {
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	wg.Add(count)
	for i := 0; i < count; i++ {
		idx := i
		go func() {
			defer wg.Done()
			err := p.Submit(runCtx, func(jCtx context.Context, env *Env) error {
				return fn(jCtx, env, idx)
			})
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				errMu.Unlock()
			}
		}()
	}
	wg.Wait()
	return firstErr
}

// Close signals workers to stop after finishing current jobs and waits for exit.
func (p *WorkerPool) Close() {
	// Signal quit first so any Submit blocked on p.tasks <- task unblocks and releases RLock.
	p.closeOnce.Do(func() { close(p.quit) })
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.wg.Wait()
}

// CloseWithTimeout signals workers to stop and waits up to timeout for them to exit.
// Returns true if all workers exited cleanly before the timeout.
func (p *WorkerPool) CloseWithTimeout(timeout time.Duration) bool {
	if p == nil {
		return true
	}
	p.closeOnce.Do(func() { close(p.quit) })
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	if timeout <= 0 {
		p.wg.Wait()
		return true
	}
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// WarmupCards preloads and compiles Lua scripts for mainCodes and extraCodes into the shared
// Env script cache before Turn 1 so the first live ISMCTS decision runs at full throughput.
func (p *WorkerPool) WarmupCards(ctx context.Context, mainCodes, extraCodes []uint32) {
	if p == nil {
		return
	}
	seenMain := make(map[uint32]bool, len(mainCodes)+24)
	mainList := make([]uint32, 0, 60)
	addMain := func(code uint32) {
		if code != 0 && !seenMain[code] && len(mainList) < 60 {
			seenMain[code] = true
			mainList = append(mainList, code)
		}
	}
	for _, c := range mainCodes {
		addMain(c)
	}
	for _, staple := range []uint32{
		14558127, 23434538, 10045474, 97268402, 24224830, 65681983,
		27204311, 94145021, 59438930, 73642296, 42141493, 84192580,
		12580477, 18144506, 14532163, 24299458, 25311006, 15693423,
	} {
		addMain(staple)
	}
	for len(mainList) < 5 {
		mainList = append(mainList, 423705)
	}

	seenExtra := make(map[uint32]bool, len(extraCodes)+6)
	extraList := make([]uint32, 0, 15)
	for _, c := range extraCodes {
		if c != 0 && !seenExtra[c] && len(extraList) < 15 {
			seenExtra[c] = true
			extraList = append(extraList, c)
		}
	}
	for _, stapleEx := range []uint32{29301450, 65741786, 90448279, 93039339} {
		if !seenExtra[stapleEx] && len(extraList) < 15 {
			seenExtra[stapleEx] = true
			extraList = append(extraList, stapleEx)
		}
	}

	warmCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = p.Submit(warmCtx, func(_ context.Context, env *Env) error {
		d, err := env.NewDuel(DuelConfig{
			Seed:      [4]uint64{1, 2, 3, 4},
			LP:        [2]uint32{8000, 8000},
			StartHand: [2]uint32{5, 5},
			DrawCount: [2]uint32{1, 1},
			MainDeck:  [2][]uint32{mainList, mainList},
			ExtraDeck: [2][]uint32{extraList, extraList},
		})
		if err == nil && d != nil {
			d.Close()
		}
		return nil
	})
}
