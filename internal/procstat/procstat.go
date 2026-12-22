// Package procstat answers questions about processes from /proc: is this
// still the process we started, what does its whole subtree cost, and how
// do we signal all of it. The app's recorded pid is `sh -c ...`; the real
// work usually happens in its descendants, so acting on one pid would lie.
package procstat

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var pageSize = int64(os.Getpagesize())

// clockTicks is USER_HZ; 100 on every Linux that matters here.
const clockTicks = 100

type proc struct {
	pid, ppid int
	pgrp      int    // process group and
	session   int    // session: inherited, and kept when a parent dies
	start     uint64 // jiffies after boot; with pid, identifies a process
	zombie    bool
	jiffies   uint64 // utime + stime
	rssPages  int64
}

// read parses one /proc/<pid>/stat.
func read(pid int) (proc, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return proc{}, false
	}
	s := string(b)
	// comm may contain spaces/parens: fields resume after the last ')'.
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 > len(s) {
		return proc{}, false
	}
	// f[n] is field n+3 of proc(5): state, ppid, pgrp, session, ... utime,
	// stime, ... starttime, ... rss
	f := strings.Fields(s[i+2:])
	if len(f) < 22 {
		return proc{}, false
	}
	ppid, _ := strconv.Atoi(f[1])
	pgrp, _ := strconv.Atoi(f[2])
	session, _ := strconv.Atoi(f[3])
	ut, _ := strconv.ParseUint(f[11], 10, 64)
	st, _ := strconv.ParseUint(f[12], 10, 64)
	start, _ := strconv.ParseUint(f[19], 10, 64)
	rss, _ := strconv.ParseInt(f[21], 10, 64)
	return proc{pid: pid, ppid: ppid, pgrp: pgrp, session: session, start: start, zombie: f[0] == "Z",
		jiffies: ut + st, rssPages: rss}, true
}

// StartTime returns the kernel start time of pid, or 0 if it is gone.
func StartTime(pid int) uint64 {
	p, _ := read(pid)
	return p.start
}

// Alive reports whether pid is still the process that started at start.
// Pids are reused, quickly so after a reboot, and a stale pid that now
// belongs to someone else must not make a dead app look alive (or get a
// stranger killed). start 0 means unknown and skips that check.
func Alive(pid int, start uint64) bool {
	if pid <= 0 {
		return false
	}
	p, ok := read(pid)
	return ok && !p.zombie && (start == 0 || p.start == start)
}

// HasArg reports whether pid was started with arg on its command line.
func HasArg(pid int, arg string) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return err == nil && slices.Contains(strings.Split(string(b), "\x00"), arg)
}

// Proc identifies one process.
type Proc struct {
	PID   int
	Start uint64
}

// Run is one run of an app: everything that came from the process Root,
// which the wrapper started as the leader of a process group of its own.
type Run struct {
	Root    int
	Start   uint64 // Root's start time
	Wrapper int    // leads the terminal session they all live in
}

// members finds the run's living processes: Root's descendants, and those
// whose parent died, which only the group they inherited still gives away.
// A group number alone could have been reused since, but not in the same
// session by something at least as old as the run.
func (r Run) members() (tree, group []Proc) {
	all := scan()
	if root, ok := all[r.Root]; ok && r.isRoot(root) {
		for _, p := range subtree(all, r.Root) {
			if !p.zombie && !r.owns(p) {
				tree = append(tree, Proc{p.pid, p.start})
			}
		}
	}
	for _, p := range all {
		if !p.zombie && r.owns(p) {
			group = append(group, Proc{p.pid, p.start})
		}
	}
	return tree, group
}

// Alive reports whether the app's own process, the one at the root of
// everything else, is still running.
func (r Run) Alive() bool {
	if r.Root <= 0 {
		return false
	}
	p, ok := read(r.Root)
	return ok && !p.zombie && r.isRoot(p)
}

// gone is a quick way to find out that nothing is left of the run.
func (r Run) gone() bool {
	return r.Root <= 0 || (!r.Alive() && syscall.Kill(-r.Root, 0) == syscall.ESRCH)
}

func (r Run) isRoot(p proc) bool {
	if r.Start == 0 { // recorded by phoned 0.4, which didn't note it
		return p.ppid == r.Wrapper || p.session == r.Wrapper
	}
	return p.start == r.Start
}

func (r Run) owns(p proc) bool {
	return r.Root > 0 && p.pgrp == r.Root && p.session == r.Wrapper && p.start >= r.Start
}

// Signal sends sig to every process of the run and returns them. The group
// gets it from the kernel in one go, so that a process starting another at
// this very moment can't leave one behind.
func (r Run) Signal(sig syscall.Signal) []Proc {
	tree, group := r.members()
	if len(group) > 0 {
		syscall.Kill(-r.Root, sig)
	}
	for _, p := range tree {
		if Alive(p.PID, p.Start) {
			syscall.Kill(p.PID, sig)
		}
	}
	return append(tree, group...)
}

// Terminate asks the whole run to exit, waits up to grace, and kills what
// is left. What only appears while the others are shutting down belongs to
// that, so it's left alone until they are done.
func (r Run) Terminate(grace time.Duration) {
	if r.gone() {
		return
	}
	asked := r.Signal(syscall.SIGTERM)
	for end := time.Now().Add(grace); len(asked) > 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			r.Signal(syscall.SIGKILL)
			for _, p := range asked { // including any whose parent is gone
				if Alive(p.PID, p.Start) {
					syscall.Kill(p.PID, syscall.SIGKILL)
				}
			}
			return
		}
		if !AnyAlive(asked) {
			asked = r.Signal(syscall.SIGTERM)
		}
	}
}

// AnyAlive reports whether at least one of procs is still running.
func AnyAlive(procs []Proc) bool {
	for _, p := range procs {
		if Alive(p.PID, p.Start) {
			return true
		}
	}
	return false
}

// scan reads every /proc/<pid>/stat once. One pass serves all apps.
func scan() map[int]proc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	procs := make(map[int]proc, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if p, ok := read(pid); ok {
			procs[pid] = p
		}
	}
	return procs
}

// subtree returns root plus all transitive children present in procs.
func subtree(procs map[int]proc, root int) []proc {
	children := map[int][]int{}
	for _, p := range procs {
		children[p.ppid] = append(children[p.ppid], p.pid)
	}
	var out []proc
	stack := []int{root}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		p, ok := procs[pid]
		if !ok {
			continue
		}
		out = append(out, p)
		stack = append(stack, children[pid]...)
	}
	return out
}

// Usage is one app's resource reading.
type Usage struct {
	CPUPercent float64
	MemBytes   int64
}

// Sampler computes CPU% from jiffie deltas between successive Sample calls,
// so the first reading for an app reports memory only.
type Sampler struct {
	mu   sync.Mutex
	last map[int]samplePoint
}

type samplePoint struct {
	jiffies uint64
	at      time.Time
}

func NewSampler() *Sampler {
	return &Sampler{last: map[int]samplePoint{}}
}

// Sample returns usage per requested root pid. Roots that no longer exist
// are absent from the result and forgotten.
func (s *Sampler) Sample(roots []int) map[int]Usage {
	procs := scan()
	if procs == nil {
		return nil
	}
	now := time.Now()
	out := make(map[int]Usage, len(roots))

	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[int]bool{}
	for _, root := range roots {
		tree := subtree(procs, root)
		if len(tree) == 0 {
			continue
		}
		seen[root] = true
		var jiffies uint64
		var rss int64
		for _, p := range tree {
			jiffies += p.jiffies
			rss += p.rssPages
		}
		u := Usage{MemBytes: rss * pageSize}
		if prev, ok := s.last[root]; ok && now.After(prev.at) && jiffies >= prev.jiffies {
			dt := now.Sub(prev.at).Seconds()
			u.CPUPercent = float64(jiffies-prev.jiffies) / clockTicks / dt * 100
		}
		s.last[root] = samplePoint{jiffies: jiffies, at: now}
		out[root] = u
	}
	for pid := range s.last {
		if !seen[pid] {
			delete(s.last, pid)
		}
	}
	return out
}
