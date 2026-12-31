package piousb

import (
	"bytes"
	"testing"
)

// decode undoes the encoding: symbols to line states, NRZI and bit stuffing.
func decode(t *testing.T, p *txPacket) []byte {
	t.Helper()
	var bits []byte
	k, ones := false, 0
	for i := 0; ; i++ {
		if i >= int(p.n)*4 {
			t.Fatal("no end of packet")
		}
		sym := p.buf[i/4] >> (6 - 2*(i%4)) & 3
		if sym == symSE0 {
			break
		}
		// The transmitter alternates between two "out" instructions. From
		// either, symK leads to the J state and symJ to the K state.
		next := sym == symJ
		if next != k {
			if ones != 6 {
				bits = append(bits, 0)
			}
			ones = 0
		} else {
			if ones++; ones > 6 {
				t.Fatal("more than 6 ones")
			}
			bits = append(bits, 1)
		}
		k = next
	}
	if len(bits)%8 != 0 {
		t.Fatalf("%d bits", len(bits))
	}
	out := make([]byte, len(bits)/8)
	for i, b := range bits {
		out[i/8] |= b << (i % 8)
	}
	return out
}

func TestTokens(t *testing.T) {
	// Known packets: SETUP to address 0, SOF 0x001 and IN to 0x15 endpoint 0xe.
	for _, c := range []struct {
		pid   byte
		value uint16
		want  []byte
	}{
		{pidSetup, tokenValue(0, 0), []byte{0x80, 0x2d, 0x00, 0x10}},
		{pidSOF, 1, []byte{0x80, 0xa5, 0x01, 0xe8}},
		{pidIn, tokenValue(0x15, 0xe), []byte{0x80, 0x69, 0x15, 0xef}},
	} {
		var p txPacket
		p.token(c.pid, c.value)
		if got := decode(t, &p); !bytes.Equal(got, c.want) {
			t.Errorf("got % x, want % x", got, c.want)
		}
	}
}

func TestData(t *testing.T) {
	// GET_DESCRIPTOR(device), whose CRC is known.
	var p txPacket
	p.data(false, []byte{0x80, 6, 0, 1, 0, 0, 0x40, 0})
	want := []byte{0x80, 0xc3, 0x80, 6, 0, 1, 0, 0, 0x40, 0, 0xdd, 0x94}
	if got := decode(t, &p); !bytes.Equal(got, want) {
		t.Errorf("got % x, want % x", got, want)
	}

	for n := 0; n <= maxData; n++ {
		for _, fill := range []byte{0x00, 0xff, 0x7e, 0xa5} {
			data := bytes.Repeat([]byte{fill}, n)
			p.data(true, data)
			got := decode(t, &p)
			if len(got) != n+4 || got[1] != pidData1 || !bytes.Equal(got[2:n+2], data) {
				t.Fatalf("size %d: got % x", n, got)
			}
			if ^crc16(got[2:]) != crc16Residue {
				t.Fatalf("size %d: wrong residue", n)
			}
		}
	}
}

func TestProgramsFillThePIO(t *testing.T) {
	if n := len(txLowPin) + len(edgeDetector) + len(decoder); n > 32 {
		t.Errorf("programs have %d instructions", n)
	}
}
