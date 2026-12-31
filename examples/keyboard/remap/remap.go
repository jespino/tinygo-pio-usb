// Package remap changes the digits typed on a keyboard to the next number: 1
// types 2, and 9 types 10.
package remap

// Report is a boot keyboard report: modifiers, a reserved byte and up to 6 keys.
type Report [8]byte

// HID usages. In both groups of digits, 0 comes after 9.
const (
	errorRollOver = 0x01
	key1          = 0x1e
	key0          = 0x27
	keypad1       = 0x59
	keypad0       = 0x62
)

type key struct {
	in  byte // key held on the keyboard
	out byte // key held for the computer, or 0
}

// Remapper keeps the keys that are held down.
type Remapper struct {
	held [6]key
	last Report
}

// Update processes a report of the keyboard and calls send with the reports for
// the computer.
//
// Digits only change when they are typed without modifiers, so symbols such as
// Shift+1 and shortcuts such as Ctrl+1 still work. The digits of the keypad are
// arrows when Num Lock is off, and then they do not change either.
func (r *Remapper) Update(in Report, numLock bool, send func(Report)) {
	if in[2] == errorRollOver {
		return // too many keys: the keyboard does not know which ones
	}
	mods := in[0]
	for i := range r.held {
		if !contains(in[2:], r.held[i].in) {
			r.held[i] = key{}
		}
	}
	for _, k := range in[2:] {
		if k == 0 || r.isHeld(k) {
			continue
		}
		out := k
		if mods == 0 {
			first := byte(0)
			if k >= key1 && k <= key0 {
				first = key1
			} else if k >= keypad1 && k <= keypad0 && numLock {
				first = keypad1
			}
			if first != 0 {
				switch k - first {
				case 9: // 0
					out = first
				case 8: // 9
					r.typeTen(first, send)
					out = 0
				default:
					out = k + 1
				}
			}
		}
		r.hold(key{k, out})
		r.flush(mods, send)
	}
	r.flush(mods, send)
}

// typeTen types 1 and 0. The key does not repeat if it is held.
func (r *Remapper) typeTen(first byte, send func(Report)) {
	one, zero := first, first+9
	// If they are already held, they must be released to be typed again.
	for i := range r.held {
		if o := r.held[i].out; o == one || o == zero {
			r.held[i].out = 0
		}
	}
	r.flush(0, send)
	for _, k := range [2]byte{one, zero} {
		rep := r.report(0)
		for i := 2; i < len(rep); i++ {
			if rep[i] == 0 {
				rep[i] = k
				break
			}
		}
		r.send(rep, send)
		r.flush(0, send)
	}
}

func (r *Remapper) isHeld(in byte) bool {
	for _, k := range r.held {
		if k.in == in {
			return true
		}
	}
	return false
}

func (r *Remapper) hold(k key) {
	for i := range r.held {
		if r.held[i].in == 0 {
			r.held[i] = k
			return
		}
	}
}

func (r *Remapper) report(mods byte) (rep Report) {
	rep[0] = mods
	n := 2
	for _, k := range r.held {
		if k.out != 0 && !contains(rep[2:], k.out) {
			rep[n] = k.out
			n++
		}
	}
	return rep
}

// flush sends the current state if it has changed.
func (r *Remapper) flush(mods byte, send func(Report)) { r.send(r.report(mods), send) }

func (r *Remapper) send(rep Report, send func(Report)) {
	if rep != r.last {
		r.last = rep
		send(rep)
	}
}

func contains(keys []byte, k byte) bool {
	for _, v := range keys {
		if v == k {
			return true
		}
	}
	return false
}
