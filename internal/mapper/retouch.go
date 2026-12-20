package mapper

import "time"

// retouchDelays are the waits before each re-touch of the stamp after a
// download finished, when no openProject follows the touch.
//
// A download can finish before TypeScript has started watching the stamp
// (a project opening with a .ct file already shown); that touch is lost and
// the import would stay "downloading…". Touching again a few times, with
// backoff, reaches the watcher once it exists. The schedule is bounded: it
// ends after the last delay, and any openProject ends it at once.
var retouchDelays = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	16 * time.Second,
}

// retouchState is the pending re-touch, owned by the serve loop.
type retouchState struct {
	gen  int         // generation of the pending timer; stale firings carry an older one
	step int         // index in retouchDelays of the pending timer
	stop func() bool // stops the pending timer; nil when none is pending
}

// scheduleRetouch starts the re-touch schedule from its first delay,
// replacing a pending one.
func (s *server) scheduleRetouch() {
	s.cancelRetouch()
	s.armRetouch(0)
}

// armRetouch starts the timer of step. The timer only hands its generation
// to the serve loop, and gives up once Serve returned.
func (s *server) armRetouch(step int) {
	s.retouch.gen++
	s.retouch.step = step
	gen := s.retouch.gen
	afterFunc := s.opts.AfterFunc
	if afterFunc == nil {
		afterFunc = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	s.retouch.stop = afterFunc(retouchDelays[step], func() {
		select {
		case s.retouchC <- gen:
		case <-s.done:
		}
	})
}

// cancelRetouch stops the pending re-touch, if any. A timer that fired
// already is ignored by fireRetouch: its generation is stale.
func (s *server) cancelRetouch() {
	if s.retouch.stop != nil {
		s.retouch.stop()
		s.retouch.stop = nil
	}
	s.retouch.gen++
}

// fireRetouch touches the stamp for the pending timer of generation gen and
// arms the next step, if any. It never starts a download.
func (s *server) fireRetouch(gen int) {
	if s.retouch.stop == nil || gen != s.retouch.gen {
		return
	}
	s.retouch.stop = nil
	_ = s.touchStamp()
	if next := s.retouch.step + 1; next < len(retouchDelays) {
		s.armRetouch(next)
	}
}
