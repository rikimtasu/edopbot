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
	if env == nil || env.ptr == nil {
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
