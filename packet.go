package piousb

// Packet identifiers, with their check bits.
const (
	pidOut   = 0xe1
	pidIn    = 0x69
	pidSOF   = 0xa5
	pidSetup = 0x2d
	pidData0 = 0xc3
	pidData1 = 0x4b
	pidAck   = 0xd2
	pidNak   = 0x5a
	pidStall = 0x1e

	syncByte = 0x80
)

// Symbols of the transmitter, which are addresses of its program. Its two "out"
// instructions are in opposite line states, so a symbol means the state to go to
// only in combination with the current one: K keeps the program in the same
// instruction or goes to the first one, and J goes to the other.
const (
	symSE0  = 0
	symK    = 1
	symComp = 2
	symJ    = 3
)

const (
	maxData = 64
	// maxEncoded is the size of a packet with SYNC, PID, data and CRC, after
	// stuffing a bit for every 6, at 4 symbols per byte, plus the tail.
	maxEncoded = (maxData+4)*2*7/6 + 3
)

// crc16Table is filled in at startup so that it is stored in RAM: a constant
// table would be in flash, where a cache miss takes longer than a USB bit.
var crc16Table [256]uint16

func init() {
	for i := range crc16Table {
		c := uint16(i)
		for b := 0; b < 8; b++ {
			if c&1 != 0 {
				c = c>>1 ^ 0xa001
			} else {
				c >>= 1
			}
		}
		crc16Table[i] = c
	}
}

// crc16Residue is the CRC of any correct data followed by its CRC.
const crc16Residue = 0xb001

func crc16(data []byte) uint16 {
	crc := uint16(0xffff)
	for _, b := range data {
		crc = crc>>8 ^ crc16Table[byte(crc)^b]
	}
	return ^crc
}

// crc5 is the CRC of the 11 bits of a token.
func crc5(v uint16) uint8 {
	crc := uint16(0x1f)
	for i := 0; i < 11; i++ {
		if (crc^v>>i)&1 != 0 {
			crc = crc>>1 ^ 0x14
		} else {
			crc >>= 1
		}
	}
	return uint8(crc ^ 0x1f)
}

// encoder converts bytes to transmitter symbols: NRZI with bit stuffing.
type encoder struct {
	buf   *[maxEncoded]byte
	n     int  // symbols written
	ones  int  // consecutive ones
	other bool // the line is in the K state
}

func (e *encoder) put(sym byte) {
	i, shift := e.n>>2, 6-2*(e.n&3)
	if shift == 6 {
		e.buf[i] = 0
	}
	e.buf[i] |= sym << shift
	e.n++
}

func (e *encoder) zero() {
	if e.other {
		e.put(symK)
	} else {
		e.put(symJ)
	}
	e.other = !e.other
	e.ones = 0
}

func (e *encoder) byte(b byte) {
	for i := 0; i < 8; i++ {
		if b>>i&1 == 0 {
			e.zero()
			continue
		}
		if e.other {
			e.put(symJ)
		} else {
			e.put(symK)
		}
		if e.ones++; e.ones == 6 {
			e.zero()
		}
	}
}

// finish adds the end of packet and returns the length in bytes.
func (e *encoder) finish() uint32 {
	e.put(symSE0)
	e.put(symComp)
	e.put(symK)
	for e.n&3 != 0 {
		e.put(symK)
	}
	return uint32(e.n >> 2)
}

// txPacket is an encoded packet.
type txPacket struct {
	buf [maxEncoded]byte
	n   uint32
}

func (p *txPacket) begin() encoder {
	return encoder{buf: &p.buf}
}

// handshake encodes a packet with just a PID.
func (p *txPacket) handshake(pid byte) {
	e := p.begin()
	e.byte(syncByte)
	e.byte(pid)
	p.n = e.finish()
}

// token encodes a SETUP, IN, OUT or SOF packet with its 11-bit value.
func (p *txPacket) token(pid byte, value uint16) {
	e := p.begin()
	e.byte(syncByte)
	e.byte(pid)
	e.byte(byte(value))
	e.byte(crc5(value)<<3 | byte(value>>8)&7)
	p.n = e.finish()
}

// data encodes a data packet of up to maxData bytes.
func (p *txPacket) data(data1 bool, data []byte) {
	e := p.begin()
	e.byte(syncByte)
	if data1 {
		e.byte(pidData1)
	} else {
		e.byte(pidData0)
	}
	for _, b := range data {
		e.byte(b)
	}
	crc := crc16(data)
	e.byte(byte(crc))
	e.byte(byte(crc >> 8))
	p.n = e.finish()
}

// keepAlive encodes the low-speed equivalent of SOF: just an end of packet.
func (p *txPacket) keepAlive() {
	e := p.begin()
	p.n = e.finish()
}

func tokenValue(addr, ep uint8) uint16 {
	return uint16(ep&0xf)<<7 | uint16(addr&0x7f)
}

// ackTail returns the ACK packet as FIFO words for the fast launch of
// Host.receiveBytes. There the patched start instruction emits the first K and
// wraps to the first "out", in the J state, so the FIFO starts with the third
// bit of the packet.
func ackTail() (words [5]uint32) {
	var p txPacket
	p.handshake(pidAck)
	for i := range words {
		next := uint32(symK<<2 | symK)
		if i+1 < len(words) {
			next = uint32(p.buf[i+1] >> 4)
		}
		words[i] = uint32(p.buf[i])<<28 | next<<24
	}
	return words
}
