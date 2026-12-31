package remap

import "testing"

// typed returns what a computer would type with the reports.
type computer struct {
	last Report
	text string
}

func (c *computer) receive(r Report) {
	for _, k := range r[2:] {
		if k == 0 || contains(c.last[2:], k) {
			continue
		}
		switch {
		case r[0] != 0:
			c.text += "^"
			fallthrough
		default:
			c.text += name(k)
		}
	}
	c.last = r
}

func name(k byte) string {
	switch {
	case k >= 0x04 && k <= 0x1d:
		return string(rune('a' + k - 4))
	case k >= key1 && k <= key0:
		return string("1234567890"[k-key1])
	case k >= keypad1 && k <= keypad0:
		return "k" + string("1234567890"[k-keypad1])
	}
	return "?"
}

func TestUpdate(t *testing.T) {
	press := func(mods byte, keys ...byte) (r Report) {
		r[0] = mods
		copy(r[2:], keys)
		return r
	}
	const a, k9 = 0x04, key0 - 1
	up := press(0)
	for _, c := range []struct {
		name    string
		numLock bool
		in      []Report
		want    string
	}{
		{"letter", false, []Report{press(0, a), up}, "a"},
		{"1", false, []Report{press(0, key1), up}, "2"},
		{"8", false, []Report{press(0, k9-1), up}, "9"},
		{"9", false, []Report{press(0, k9), up}, "10"},
		{"0", false, []Report{press(0, key0), up}, "1"},
		{"99", false, []Report{press(0, k9), up, press(0, k9), up}, "1010"},
		{"held and repeated reports", false, []Report{press(0, k9), press(0, k9), up}, "10"},
		{"overlapping 1 and 2", false, []Report{press(0, key1), press(0, key1, key1+1), press(0, key1+1), up}, "23"},
		{"0 held and 9", false, []Report{press(0, key0), press(0, key0, k9), press(0, key0), up}, "110"},
		{"letter held and 9", false, []Report{press(0, a), press(0, a, k9), press(0, a), up}, "a10"},
		{"six keys", false, []Report{press(0, 4, 5, 6, 7, 8, k9), up}, "abcde10"},
		{"shift+1", false, []Report{press(2), press(2, key1), press(2), up}, "^1"},
		{"shift after 1", false, []Report{press(0, key1), press(2, key1), press(2), up}, "2"},
		{"rollover error", false, []Report{press(0, a), press(0, 1, 1, 1, 1, 1, 1), press(0, a), up}, "a"},
		{"keypad with Num Lock", true, []Report{press(0, keypad1), up, press(0, keypad0-1), up}, "k2k1k0"},
		{"keypad without Num Lock", false, []Report{press(0, keypad1), up}, "k1"},
	} {
		var r Remapper
		var pc computer
		for _, in := range c.in {
			r.Update(in, c.numLock, pc.receive)
		}
		if pc.text != c.want {
			t.Errorf("%s: typed %q, want %q", c.name, pc.text, c.want)
		}
		if pc.last != up {
			t.Errorf("%s: keys left pressed: % x", c.name, pc.last)
		}
	}
}
