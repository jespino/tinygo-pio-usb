//go:build rp2040

package piousb

import (
	"device/rp"
	"machine"
	"runtime/interrupt"
	"runtime/volatile"
	"time"
	"unsafe"

	pio "github.com/tinygo-org/pio/rp2-pio"

	"github.com/jespino/tinygo-pio-usb/usbhost"
)

// Everything that runs during a transaction is in RAM (section .ramfuncs),
// because a flash cache miss can take longer than the time that USB gives to
// answer. For the same reason it does not call the runtime or package pio.

// Config is the configuration of a [Host]. The zero value of all fields but
// DP is a good default.
type Config struct {
	// DP is the pin of D+. D- must be the next one, or the previous one if
	// Swapped is set.
	DP      machine.Pin
	Swapped bool
	// PIO is the PIO block to use, pio.PIO0 by default. It is used completely:
	// all of its program memory and three state machines.
	PIO *pio.PIO
	// DMAChannel is 11 by default. TinyGo itself uses channels 0 and 1.
	DMAChannel uint8
}

type smRegs struct {
	CLKDIV, EXECCTRL, SHIFTCTRL, ADDR, INSTR, PINCTRL volatile.Register32
}

type pioRegs struct {
	CTRL, FSTAT, FDEBUG, FLEVEL volatile.Register32
	TXF, RXF                    [4]volatile.Register32
	IRQ, IRQ_FORCE, SYNC_BYPASS volatile.Register32
	_                           [3]volatile.Register32
	INSTR_MEM                   [32]volatile.Register32
	SM                          [4]smRegs
}

type dmaRegs struct {
	READ_ADDR, WRITE_ADDR, TRANS_COUNT, CTRL_TRIG volatile.Register32
	AL1_CTRL, AL1_READ_ADDR, AL1_WRITE_ADDR       volatile.Register32
	AL1_TRANS_COUNT_TRIG                          volatile.Register32
}

// State machines.
const (
	smTx   = 0
	smRx   = 1
	smEdge = 2
)

// Aliases of a register that set or clear the written bits atomically.
const (
	aliasSet   = 0x2000
	aliasClear = 0x3000
)

const (
	fdebugTxStall = 1 << (24 + smTx)
	fstatRxEmpty  = 1 << (8 + smRx)
	ctrlRestart   = 1 << 4
	ctrlClkdiv    = 1 << 8
	fjoinRx       = 1 << 31
	fjoinTx       = 1 << 30
	dmaBusy       = 1 << 24
)

// Results of a transaction, besides the PID of the answer.
const (
	resultNone = 0 // no answer
	resultBad  = 1 // corrupted answer
)

// Host is a USB host port on two GPIO pins. It implements [usbhost.Controller].
type Host struct {
	regs           *pioRegs
	tx, rx, edge   *smRegs
	ctrlSet        *volatile.Register32
	ctrlClear      *volatile.Register32
	rxShiftXor     *volatile.Register32
	dma            *dmaRegs
	txProgram      *[5]uint16 // program for the current speed
	txStartInstr   uint32
	edgeJmp, rxJmp uint32
	dpMask, dmMask uint32
	dpCtrl, dmCtrl *volatile.Register32
	pinCtrlBase    uint32
	lowSpeed       bool

	lowestPin machine.Pin
	dp, dm    machine.Pin

	ackWords  [5]uint32
	ack       txPacket
	tokenPkt  txPacket
	dataPkt   txPacket
	sof       txPacket
	keepalive txPacket
	rxBuf     [128]byte
	rxLen     uint32

	// Shared with the frame interrupt.
	nextFrame volatile.Register32
	frame     volatile.Register32
	state     volatile.Register8
}

// Values of Host.state.
const (
	stateIdle      = iota // no frames: waiting for a device or resetting it
	stateOperating        // sending frames
	stateLost             // the device was disconnected
)

var _ usbhost.Controller = (*Host)(nil)

// active is the host that the frame interrupt serves.
var active *Host

// New returns a host, which must be configured before using it.
func New() *Host { return &Host{} }

// Configure takes the hardware and starts looking for devices.
//
// The system clock must be a multiple of 48 MHz, and at least 96 MHz: call
// [SetSystemClock] first. Only one host can be configured in a program.
func (h *Host) Configure(cfg Config) error {
	if active != nil {
		return ErrInUse
	}
	clock := systemClock()
	if clock%48_000_000 != 0 || clock < 96_000_000 {
		return ErrClock
	}
	h.dp, h.dm = cfg.DP, cfg.DP+1
	h.lowestPin = h.dp
	if cfg.Swapped {
		h.dm = cfg.DP - 1
		h.lowestPin = h.dm
	}
	if h.dp > 29 || h.dm > 29 {
		return ErrPins
	}
	block := cfg.PIO
	if block == nil {
		block = pio.PIO0
	}
	channel := cfg.DMAChannel
	if channel == 0 {
		channel = 11
	}
	if channel > 11 {
		return ErrInUse
	}

	// Loading the transmitter first guarantees that it is at address 0.
	if !block.CanAddProgramAtOffset(txLowPin[:], 0, 0) {
		return ErrInUse
	}
	for i := uint8(0); i < 3; i++ {
		if block.StateMachine(i).IsClaimed() {
			return ErrInUse
		}
	}
	block.AddProgramAtOffset(txLowPin[:], 0, 0)
	rxOffset, err := block.AddProgram(decoder[:], -1)
	if err != nil {
		block.ClearProgramSection(0, uint8(len(txLowPin)))
		return ErrInUse
	}
	edgeOffset, err := block.AddProgram(edgeDetector[:], -1)
	if err != nil {
		block.ClearProgramSection(0, uint8(len(txLowPin)))
		block.ClearProgramSection(rxOffset, uint8(len(decoder)))
		return ErrInUse
	}
	for i := uint8(0); i < 3; i++ {
		block.StateMachine(i).TryClaim()
	}

	h.regs = (*pioRegs)(unsafe.Pointer(block.HW()))
	h.tx, h.rx, h.edge = &h.regs.SM[smTx], &h.regs.SM[smRx], &h.regs.SM[smEdge]
	h.ctrlSet = alias(&h.regs.CTRL, aliasSet)
	h.ctrlClear = alias(&h.regs.CTRL, aliasClear)
	h.rxShiftXor = alias(&h.rx.SHIFTCTRL, 0x1000)
	h.dma = (*dmaRegs)(unsafe.Pointer(uintptr(unsafe.Pointer(rp.DMA)) + uintptr(channel)*0x40))
	h.dpMask, h.dmMask = 1<<h.dp, 1<<h.dm
	h.dpCtrl, h.dmCtrl = pinCtrl(h.dp), pinCtrl(h.dm)
	h.edgeJmp = insJmp | uint32(edgeOffset)
	h.rxJmp = insJmp | uint32(rxOffset)

	h.ack.handshake(pidAck)
	h.ackWords = ackTail()
	h.keepalive.keepAlive()
	h.sof.token(pidSOF, 0)

	h.configurePins(block)
	h.configureStateMachines(block, rxOffset, edgeOffset)

	// 8-bit transfers from memory to the transmitter, paced by it.
	treq := uint32(block.BlockIndex())*8 + smTx
	h.dma.WRITE_ADDR.Set(uint32(uintptr(unsafe.Pointer(&h.regs.TXF[smTx]))))
	h.dma.AL1_CTRL.Set(1 | // enable
		1<<4 | // increment the read address
		uint32(channel)<<11 | // do not chain
		treq<<15 |
		1<<21) // no interrupts

	h.setSpeed(usbhost.FullSpeed, clock)
	active = h
	h.startFrames()
	return nil
}

func alias(r *volatile.Register32, offset uintptr) *volatile.Register32 {
	return (*volatile.Register32)(unsafe.Pointer(uintptr(unsafe.Pointer(r)) + offset))
}

func pinCtrl(p machine.Pin) *volatile.Register32 {
	return (*volatile.Register32)(unsafe.Pointer(uintptr(unsafe.Pointer(&rp.IO_BANK0.GPIO0_CTRL)) + uintptr(p)*8))
}

func (h *Host) configurePins(block *pio.PIO) {
	sm := block.StateMachine(smTx)
	mask := h.dpMask | h.dmMask
	sm.SetPindirsMasked(0, mask)
	sm.SetPinsMasked(h.dpMask, mask)
	// The programs expect inverted inputs (INOVER = 1).
	h.pinCtrlBase = uint32(6+block.BlockIndex()) | 1<<16
	for _, p := range []machine.Pin{h.dp, h.dm} {
		p.Configure(machine.PinConfig{Mode: block.PinMode()})
		// Fast slew rate, Schmitt trigger, pull-down, 12 mA, input enabled.
		pad := (*volatile.Register32)(unsafe.Pointer(uintptr(unsafe.Pointer(&rp.PADS_BANK0.GPIO0)) + uintptr(p)*4))
		pad.Set(1 | 1<<1 | 1<<2 | 3<<4 | 1<<6)
		pinCtrl(p).Set(h.pinCtrlBase)
	}
}

func (h *Host) configureStateMachines(block *pio.PIO, rxOffset, edgeOffset uint8) {
	cfg := pio.DefaultStateMachineConfig()
	cfg.SetWrap(txWrapTarget, txWrap)
	cfg.SetSidesetParams(2, false, false)
	cfg.SetOutShift(false, true, 8)
	cfg.SetFIFOJoin(pio.FifoJoinTx)
	cfg.SetOutPins(h.lowestPin, 2)
	cfg.SetSetPins(h.lowestPin, 2)
	cfg.SetSidesetPins(h.lowestPin)
	block.StateMachine(smTx).Init(txWrapTarget, cfg)

	cfg = pio.DefaultStateMachineConfig()
	cfg.SetWrap(rxOffset+decoderWrapTarget, rxOffset+decoderWrap)
	cfg.SetInShift(true, true, 8)
	cfg.SetFIFOJoin(pio.FifoJoinRx)
	block.StateMachine(smRx).Init(rxOffset, cfg)
	h.rx.INSTR.Set(insMovOSROnes)

	cfg = pio.DefaultStateMachineConfig()
	cfg.SetWrap(edgeOffset+edgeWrapTarget, edgeOffset+edgeWrap)
	cfg.SetInShift(false, false, 8)
	block.StateMachine(smEdge).Init(edgeOffset, cfg)
}

// setSpeed adapts the state machines to the speed of the device. At low speed
// the J and K states are the opposite, so D+ and D- are swapped.
func (h *Host) setSpeed(speed usbhost.Speed, clock uint32) {
	h.lowSpeed = speed == usbhost.LowSpeed
	h.ctrlClear.Set(1<<smTx | 1<<smRx | 1<<smEdge)
	j, k := h.dp, h.dm // pins that are high in the J and K states
	bit := clock / 12_000_000
	if h.lowSpeed {
		j, k = k, j
		bit *= 8
	}
	if j == h.lowestPin {
		h.txProgram = &txLowPin
		h.txStartInstr = insJmp | txStart | sideLowPin
	} else {
		h.txProgram = &txHighPin
		h.txStartInstr = insJmp | txStart | sideHighPin
	}
	for i, ins := range h.txProgram {
		h.regs.INSTR_MEM[i].Set(uint32(ins))
	}
	h.tx.CLKDIV.Set(bit / 4 << 16)
	h.edge.CLKDIV.Set(bit / 8 << 16)
	h.rx.CLKDIV.Set(1 << 16)
	setJmpPin(h.rx, j)
	setJmpPin(h.edge, k)
	h.edge.PINCTRL.ReplaceBits(uint32(j), 0x1f, 15) // base of "in"

	// Leave the transmitter waiting for data with the pins released.
	xor := alias(&h.tx.SHIFTCTRL, 0x1000)
	xor.Set(fjoinTx)
	xor.Set(fjoinTx)
	h.tx.INSTR.Set(h.txStartInstr&^0x1f | txReset)
	h.regs.IRQ.Set(maskRxAll | 1<<irqTxEOP)
	h.edge.INSTR.Set(h.edgeJmp)
	h.ctrlSet.Set((1<<smTx|1<<smEdge)*(1|ctrlClkdiv) | (1<<smTx|1<<smEdge)*ctrlRestart)
	h.tx.INSTR.Set(h.txStartInstr&^0x1f | txReset)
}

func setJmpPin(sm *smRegs, p machine.Pin) {
	sm.EXECCTRL.ReplaceBits(uint32(p), 0x1f, 24)
}

// lineState returns the levels of D+ and D-.
//
//go:inline
func (h *Host) lineState() (dp, dm bool) {
	in := rp.SIO.GPIO_IN.Get()
	return in&h.dpMask == 0, in&h.dmMask == 0 // inputs are inverted
}

// Connected implements [usbhost.Controller].
func (h *Host) Connected() bool {
	switch h.state.Get() {
	case stateOperating:
		return true
	case stateLost:
		h.state.Set(stateIdle)
		return false
	}
	dp, dm := h.lineState()
	return dp != dm
}

// FrameNumber returns the number of frames sent, one per millisecond.
func (h *Host) FrameNumber() uint32 { return h.frame.Get() }

// BusReset implements [usbhost.Controller].
func (h *Host) BusReset() (usbhost.Speed, error) {
	h.state.Set(stateIdle)
	dp, dm := h.lineState()
	if dp == dm {
		return 0, usbhost.ErrDisconnected
	}
	speed := usbhost.FullSpeed
	if dm {
		speed = usbhost.LowSpeed
	}
	h.setSpeed(speed, systemClock())

	// Drive both pins low: output override low, output enable override high.
	const se0 = 2<<8 | 3<<12
	h.dpCtrl.Set(h.pinCtrlBase | se0)
	h.dmCtrl.Set(h.pinCtrlBase | se0)
	time.Sleep(50 * time.Millisecond)
	h.dpCtrl.Set(h.pinCtrlBase)
	h.dmCtrl.Set(h.pinCtrlBase)
	time.Sleep(100 * time.Microsecond)
	h.state.Set(stateOperating)
	return speed, nil
}

// Setup implements [usbhost.Controller].
func (h *Host) Setup(addr uint8, packet *[8]byte) error {
	h.tokenPkt.token(pidSetup, tokenValue(addr, 0))
	h.dataPkt.data(false, packet[:])
	return h.send()
}

// Out implements [usbhost.Controller].
func (h *Host) Out(addr, ep uint8, data1 bool, src []byte) error {
	if len(src) > maxData {
		return usbhost.ErrOverflow
	}
	h.tokenPkt.token(pidOut, tokenValue(addr, ep))
	h.dataPkt.data(data1, src)
	return h.send()
}

func (h *Host) send() error {
	mask, err := h.lockBus()
	if err != nil {
		return err
	}
	result := h.outTransaction()
	interrupt.Restore(mask)
	if result == pidAck {
		return nil
	}
	return resultError(result)
}

// In implements [usbhost.Controller].
func (h *Host) In(addr, ep uint8, data1 bool, dst []byte) (int, error) {
	h.tokenPkt.token(pidIn, tokenValue(addr, ep))
	mask, err := h.lockBus()
	if err != nil {
		return 0, err
	}
	result := h.inTransaction()
	interrupt.Restore(mask)
	switch result {
	case pidData0, pidData1:
	default:
		return 0, resultError(result)
	}
	if (result == pidData1) != data1 {
		return 0, usbhost.ErrToggle
	}
	data := h.rxBuf[2 : h.rxLen-2]
	n := copy(dst, data)
	if n < len(data) {
		return n, usbhost.ErrOverflow
	}
	return n, nil
}

func resultError(result uint8) error {
	switch result {
	case pidNak:
		return usbhost.ErrNAK
	case pidStall:
		return usbhost.ErrStall
	case resultNone:
		return usbhost.ErrNoResponse
	}
	return usbhost.ErrBus
}

// lockBus disables interrupts at a moment when there is time for a transaction
// before the next frame.
func (h *Host) lockBus() (interrupt.State, error) {
	need := int32(100) // microseconds, for 64 bytes at full speed
	if h.lowSpeed {
		need = 250 // for 8 bytes at low speed
	}
	start := micros()
	for {
		mask := interrupt.Disable()
		if h.state.Get() != stateOperating {
			interrupt.Restore(mask)
			return 0, usbhost.ErrDisconnected
		}
		if int32(h.nextFrame.Get()-micros()) >= need {
			return mask, nil
		}
		interrupt.Restore(mask)
		if micros()-start > 3000 {
			// Frames are stopped: the caller has disabled interrupts.
			return 0, usbhost.ErrBus
		}
	}
}

//go:inline
func micros() uint32 { return rp.TIMER.TIMERAWL.Get() }

// Frames use alarm 1 of the timer. TinyGo uses alarm 0 to sleep.
const (
	frameAlarm = 1 << 1
	frameTime  = 1000
)

func (h *Host) startFrames() {
	next := micros() + frameTime
	h.nextFrame.Set(next)
	rp.TIMER.INTR.Set(frameAlarm)
	alias(&rp.TIMER.INTE, aliasSet).Set(frameAlarm)
	intr := interrupt.New(rp.IRQ_TIMER_IRQ_1, func(interrupt.Interrupt) { active.onFrame() })
	intr.SetPriority(0)
	intr.Enable()
	rp.TIMER.ALARM1.Set(next)
}

// onFrame runs every millisecond.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) onFrame() {
	rp.TIMER.INTR.Set(frameAlarm)
	next := h.nextFrame.Get() + frameTime
	if now := micros(); int32(next-now) < 20 {
		next = now + frameTime // interrupts were disabled for too long
	}
	h.nextFrame.Set(next)
	rp.TIMER.ALARM1.Set(next)

	if h.state.Get() != stateOperating {
		return
	}
	if h.disconnected() {
		h.state.Set(stateLost)
		return
	}
	if h.lowSpeed {
		h.transmit(&h.keepalive, false)
	} else {
		h.transmit(&h.sof, false)
	}
	n := h.frame.Get() + 1
	h.frame.Set(n)
	h.prepareSOF(n)
}

// prepareSOF is not time critical, so it can stay in flash.
//
//go:noinline
func (h *Host) prepareSOF(n uint32) {
	if !h.lowSpeed {
		h.sof.token(pidSOF, uint16(n&0x7ff))
	}
}

// disconnected reports whether the bus stays in SE0, with no pull-up.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) disconnected() bool {
	start := micros()
	for micros()-start < 3 {
		if dp, dm := h.lineState(); dp || dm {
			return false
		}
	}
	return true
}

// transmit sends a packet and returns when it ends. If armRx is set, the
// receiver starts to listen at the end of the packet.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) transmit(p *txPacket, armRx bool) {
	regs := h.regs
	h.tx.INSTR.Set(h.txStartInstr)
	h.dma.AL1_READ_ADDR.Set(uint32(uintptr(unsafe.Pointer(&p.buf))))
	h.dma.AL1_TRANS_COUNT_TRIG.Set(p.n)
	regs.IRQ.Set(1 << irqTxEOP)
	normal := uint32(h.txProgram[0])
	if armRx {
		// The end of packet instruction, "irq 0", becomes "irq clear 2", which
		// releases the edge detector at the exact moment.
		regs.INSTR_MEM[0].Set(normal | insIrqClearRx)
	}
	// The transmitter stalls after the packet, in the padding. Once DMA has
	// finished, a stall can only be that one.
	for h.dma.CTRL_TRIG.Get()&dmaBusy != 0 {
	}
	regs.FDEBUG.Set(fdebugTxStall)
	if armRx {
		// A fast answer can park the detector again, but it leaves irqRxStart.
		for regs.IRQ.Get()&(1<<irqRxEOP|1<<irqRxStart) == 1<<irqRxEOP {
		}
		regs.INSTR_MEM[0].Set(normal)
	} else {
		for regs.IRQ.Get()&(1<<irqTxEOP) == 0 && regs.FDEBUG.Get()&fdebugTxStall == 0 {
		}
		regs.IRQ.Set(1 << irqTxEOP)
	}
	done := uint32(symComp)
	if h.lowSpeed {
		done++ // wait for the J that ends the packet too
	}
	for h.tx.ADDR.Get() < done && regs.FDEBUG.Get()&fdebugTxStall == 0 {
	}
}

// parkReceiver leaves the edge detector waiting for transmit to release it.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) parkReceiver() {
	h.ctrlClear.Set(1<<smRx | 1<<smEdge)
	h.ctrlSet.Set(ctrlRestart << smEdge)
	h.edge.INSTR.Set(h.edgeJmp)
	h.regs.IRQ.Set(maskRxAll)

	h.rxShiftXor.Set(fjoinRx) // changing this bit clears the FIFO
	h.rxShiftXor.Set(fjoinRx)
	h.ctrlSet.Set(ctrlRestart << smRx)
	h.rx.INSTR.Set(h.rxJmp)
	h.rx.INSTR.Set(insSetX0)
	h.ctrlSet.Set(1<<smRx | 1<<smEdge)
	h.rxLen = 0
}

// waitStart waits for the device to answer. The limit is 16 to 18 bits.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) waitStart() bool {
	limit := uint32(3)
	if h.lowSpeed {
		limit = 12
	}
	start := micros()
	for micros()-start <= limit {
		if h.regs.IRQ.Get()&(1<<irqRxStart) != 0 {
			return true
		}
	}
	return false
}

// outTransaction sends tokenPkt and dataPkt and returns the PID of the
// handshake, or one of the result constants.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) outTransaction() uint8 {
	h.parkReceiver()
	h.transmit(&h.tokenPkt, false)
	h.transmit(&h.dataPkt, true)
	if !h.waitStart() {
		h.ctrlClear.Set(1 << smRx)
		return resultNone
	}
	h.receiveBytes(false)
	h.ctrlClear.Set(1 << smRx)
	if h.rxLen != 2 || h.rxBuf[0] != syncByte {
		return resultBad
	}
	return validHandshake(h.rxBuf[1])
}

//go:inline
func validHandshake(pid uint8) uint8 {
	if pid == pidAck || pid == pidNak || pid == pidStall {
		return pid
	}
	return resultBad
}

// receiveBytes stores a packet in rxBuf until its end. If ackReady is set, and
// the CRC is correct, it also launches the ACK left by prepareAck: that has to
// be as soon as possible, so it is done here. It returns whether the packet is a
// correct one with data, and whether the ACK was launched.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) receiveBytes(ackReady bool) (good, launched bool) {
	regs, ctrlSet := h.regs, h.ctrlSet
	mask, idle := h.dpMask|h.dmMask, h.dmMask // J with inverted inputs
	n, crc := uint32(0), uint32(0xffff)
	last := micros()
	for {
		// Read the flags first: when the end of packet is seen here, the last
		// byte is already in the FIFO.
		irq := regs.IRQ.Get()
		if regs.FSTAT.Get()&fstatRxEmpty == 0 {
			b := regs.RXF[smRx].Get() >> 24
			h.rxBuf[n&127] = byte(b)
			if n >= 2 {
				crc = crc>>8 ^ uint32(crc16Table[(crc^b)&0xff])
			}
			if n < 127 {
				n++
			}
			last = micros()
		} else if irq&(1<<irqRxEOP) != 0 {
			good = crc == crc16Residue && n >= 4
			if good && ackReady {
				// The end of packet is detected during SE0, so wait for J.
				for rp.SIO.GPIO_IN.Get()&mask != idle {
					if micros()-last > 7 {
						good = false
						break
					}
				}
				if good {
					ctrlSet.Set((1 | ctrlClkdiv) << smTx)
					launched = true
				}
			}
			break
		} else if micros()-last > 7 {
			n = 0 // no end of packet: the device was probably unplugged
			break
		}
	}
	h.rxLen = n
	return good, launched
}

// inTransaction sends tokenPkt, receives a data packet in rxBuf and
// acknowledges it. It returns the PID of the answer, or a result constant.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) inTransaction() uint8 {
	h.parkReceiver()
	h.transmit(&h.tokenPkt, true)
	if !h.waitStart() {
		h.ctrlClear.Set(1 << smRx)
		return resultNone
	}
	// The device gives us little time to acknowledge, so at full speed the
	// ACK is left ready in the transmitter while the packet arrives.
	ready := !h.lowSpeed && h.prepareAck()
	good, launched := h.receiveBytes(ready)
	switch {
	case ready:
		if launched {
			h.finishAck()
		}
		h.restoreTx(launched)
	case good:
		// Leave at least 2 bits after the end of the packet.
		if h.lowSpeed {
			start := micros()
			for micros()-start < 2 {
			}
		}
		h.transmit(&h.ack, false)
	}
	pid := h.rxBuf[1]
	good = good && h.rxBuf[0] == syncByte && (pid == pidData0 || pid == pidData1)
	h.ctrlClear.Set(1 << smRx)
	switch {
	case good:
		return pid
	case h.rxLen == 2 && h.rxBuf[0] == syncByte && (pid == pidNak || pid == pidStall):
		return pid
	}
	return resultBad
}

// prepareAck stops the transmitter with the ACK packet in its FIFO.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) prepareAck() bool {
	regs := h.regs
	start := micros()
	for regs.FDEBUG.Get()&fdebugTxStall == 0 { // end of the token padding
		if micros()-start > 1 {
			return false
		}
	}
	h.ctrlClear.Set(1 << smTx)
	// Start directly in the K state, for a whole bit: see ackTail.
	regs.INSTR_MEM[txStart].Set(uint32(h.txProgram[txStart])&0xffff ^ sideBoth | 3<<8)
	h.tx.INSTR.Set(h.txStartInstr)
	for i := 0; i < len(h.ackWords); i++ {
		regs.TXF[smTx].Set(h.ackWords[i])
	}
	regs.IRQ.Set(1 << irqTxEOP)
	regs.FDEBUG.Set(fdebugTxStall)
	return true
}

// finishAck waits for the end of the ACK launched by receiveBytes.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) finishAck() {
	regs := h.regs
	for regs.IRQ.Get()&(1<<irqTxEOP) == 0 {
	}
	regs.IRQ.Set(1 << irqTxEOP)
	for h.tx.ADDR.Get() < symComp && regs.FDEBUG.Get()&fdebugTxStall == 0 {
	}
}

// restoreTx undoes prepareAck.
//
//go:section .ramfuncs
//go:noinline
func (h *Host) restoreTx(sent bool) {
	h.regs.INSTR_MEM[txStart].Set(uint32(h.txProgram[txStart]))
	if sent {
		return
	}
	xor := (*volatile.Register32)(unsafe.Pointer(uintptr(unsafe.Pointer(&h.tx.SHIFTCTRL)) + 0x1000))
	xor.Set(fjoinTx)
	xor.Set(fjoinTx)
	h.tx.INSTR.Set(h.txStartInstr&^0x1f | txWrapTarget)
	h.ctrlSet.Set(1 << smTx)
}
