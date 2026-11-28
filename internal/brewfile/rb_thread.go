package brewfile

import (
	"runtime"
	"sync"
	"time"
)

// Threads for formula code (formula_build.rb's Thread): a test's server or
// reader runs beside the main code. Like Ruby's own, the interpreter runs
// one thread at a time under a global lock; a thread gives it up while it
// waits (a command, a pipe or socket read, accept, Process.wait, sleep,
// Thread#join) and every few thousand steps.

type rbThread struct {
	id     int64
	done   chan struct{}
	result rbValue
	err    *rbError
	killed bool
	stop   chan struct{} // closed when killed
	start  chan struct{} // closed by "start": the thread runs once registered
	state  threadState   // while it waits for the lock
}

// threadState is what each thread has of its own in the interpreter.
type threadState struct {
	cur      *rbThread // nil for the main thread
	depth    int
	deadline time.Time
	status   rbValue // $?
}

// threadKilled unwinds a killed thread; rescue doesn't catch it, ensure runs.
type threadKilled struct{}

func (in *rbInterp) saveThread() threadState {
	return threadState{cur: in.curThread, depth: in.depth, deadline: in.deadline, status: in.gvars["$?"]}
}

func (in *rbInterp) restoreThread(s threadState) {
	in.curThread, in.depth, in.deadline = s.cur, s.depth, s.deadline
	in.gvars["$?"], in.gvars["$CHILD_STATUS"] = s.status, s.status
	if s.cur != nil && s.cur.killed {
		panic(threadKilled{})
	}
}

// blocking runs f, which waits on something outside the interpreter,
// letting other threads run meanwhile. f must not touch interpreter state.
func (in *rbInterp) blocking(f func()) {
	if in.gil == nil {
		f()
		return
	}
	st := in.saveThread()
	in.gil.Unlock()
	f()
	in.gil.Lock()
	in.restoreThread(st)
}

// yieldThread lets other threads run (from tick).
func (in *rbInterp) yieldThread() {
	if in.gil != nil && len(in.threads) > 0 {
		in.blocking(runtime.Gosched)
	}
}

// mbThread is __mb_thread(op, ...): "new" (block) → id; "join" (id,
// timeout) → true, false on timeout (re-raising the thread's exception);
// "value" (id); "kill" (id); "alive" (id); "sleep" (seconds).
func (in *rbInterp) mbThread(args []rbValue, blk *rbProc, line int) rbValue {
	op := in.toS(args[0])
	thread := func() *rbThread {
		id, _ := args[1].(int64)
		for _, t := range in.threads {
			if t.id == id {
				return t
			}
		}
		in.raise("ThreadError", line, "unknown thread")
		return nil
	}
	seconds := func(v rbValue) time.Duration {
		switch n := v.(type) {
		case int64:
			return time.Duration(n) * time.Second
		case float64:
			return time.Duration(n * float64(time.Second))
		}
		return -1
	}
	switch op {
	case "current":
		if in.curThread == nil {
			return nil
		}
		return in.curThread.id
	case "new":
		if blk == nil {
			in.raise("ThreadError", line, "must be called with a block")
		}
		if in.gil == nil {
			in.gil = &sync.Mutex{}
			in.gil.Lock() // held by the main thread from now on
		}
		in.nextIO++
		t := &rbThread{id: in.nextIO, done: make(chan struct{}), stop: make(chan struct{}), start: make(chan struct{})}
		t.state = threadState{cur: t}
		in.threads = append(in.threads, t)
		go func() {
			defer close(t.done)
			<-t.start
			in.gil.Lock()
			defer in.gil.Unlock()
			defer func() {
				switch r := recover().(type) {
				case nil, threadKilled:
				case *rbError:
					if r.class != "SystemExit" {
						t.err = r
					}
				default:
					t.err = &rbError{class: "RuntimeError", msg: "thread failed", line: line}
				}
			}()
			in.restoreThread(t.state)
			t.result = in.callProc(blk, nil, nil)
		}()
		return t.id
	case "start":
		t := thread()
		select {
		case <-t.start:
		default:
			close(t.start)
		}
		return nil
	case "join", "value":
		t := thread()
		limit := time.Duration(-1)
		if len(args) > 2 && args[2] != nil {
			limit = seconds(args[2])
		}
		if w := in.waitLimit(); w > 0 && (limit < 0 || w < limit) {
			limit = w
		}
		finished := true
		in.blocking(func() {
			if limit < 0 {
				<-t.done
				return
			}
			select {
			case <-t.done:
			case <-time.After(limit):
				finished = false
			}
		})
		if !finished {
			if !in.deadline.IsZero() && time.Now().After(in.deadline) {
				in.expired(line)
			}
			return nil
		}
		if t.err != nil {
			panic(t.err)
		}
		if op == "value" {
			return t.result
		}
		return true
	case "kill":
		t := thread()
		t.kill()
		if t == in.curThread {
			panic(threadKilled{})
		}
		return nil
	case "alive":
		select {
		case <-thread().done:
			return false
		default:
			return true
		}
	case "sleep":
		d := time.Duration(-1)
		if len(args) > 1 && args[1] != nil {
			d = seconds(args[1])
		}
		if w := in.waitLimit(); w > 0 && (d < 0 || w < d) {
			start := time.Now()
			in.blocking(func() { time.Sleep(w) })
			in.expired(line)
			return int64(time.Since(start).Seconds())
		}
		var stop chan struct{} // the main thread sleeps until the end
		if in.curThread != nil {
			stop = in.curThread.stop
		}
		start := time.Now()
		in.blocking(func() {
			var tc <-chan time.Time
			if d >= 0 {
				tc = time.After(d)
			}
			select {
			case <-tc:
			case <-stop:
			}
		})
		return int64(time.Since(start).Round(time.Second).Seconds())
	}
	in.raise("ArgumentError", line, "unknown __mb_thread operation %q", op)
	return nil
}

// stopThreads kills what formula code left running when it finishes.
func (in *rbInterp) stopThreads() {
	if in.gil == nil {
		return
	}
	for _, t := range in.threads {
		t.kill()
	}
	for _, l := range in.listeners {
		l.Close()
	}
	for _, f := range in.ios {
		for _, c := range f.c {
			c.Close()
		}
	}
	threads := in.threads
	in.threads = nil
	in.gil.Unlock()
	deadline := time.After(2 * time.Second)
	for _, t := range threads {
		select {
		case <-t.done:
		case <-deadline:
		}
	}
}

func (t *rbThread) kill() {
	if !t.killed {
		t.killed = true
		close(t.stop)
		select {
		case <-t.start:
		default:
			close(t.start) // a thread that never started ends at once
		}
	}
}
