package piousb

// PIO programs, from usb_tx.pio and usb_rx.pio of Pico-PIO-USB.
// Copyright (c) 2021-2024 sekigon-gonnoc, MIT license.
//
// Together they use the 32 instructions of a PIO block.

// PIO IRQ flags that the programs use.
const (
	irqTxEOP   = 0 // the transmitter has reached the end of the packet
	irqRxEOP   = 2 // the edge detector is parked, after an end of packet
	irqRxStart = 3 // the edge detector has seen the start of a packet
	irqDecoder = 4 // the edge detector triggers the decoder, once per bit

	maskRxAll = 1<<1 | 1<<irqRxEOP | 1<<irqRxStart | 1<<irqDecoder
)

// Transmitter. It jumps to the addresses that it receives as data, 2 bits each,
// so it must be at address 0. It runs at 4 times the bit rate.
//
//	.side_set 2
//	    irq 0             side SE0 [7]
//	.wrap_target
//	    out pc, 2         side J [3]
//	    set pindirs, 0b00 side J [3]
//	    out pc, 2         side K [3]
//	start:
//	    set pindirs, 0b11 side J
//	.wrap
const (
	txWrapTarget = 1
	txWrap       = 4
	txStart      = 4
	txReset      = 2
)

// txLowPin drives the lowest pin of the pair high in the J state: D+ at full
// speed if D+ is the lowest pin.
var txLowPin = [5]uint16{0xc700, 0x6ba2, 0xeb80, 0x73a2, 0xe883}

// txHighPin is the same program with the pins swapped.
var txHighPin = [5]uint16{0xc700, 0x73a2, 0xf380, 0x6ba2, 0xf083}

const (
	sideLowPin  = 1 << 11
	sideHighPin = 2 << 11
	sideBoth    = 3 << 11
)

// Edge detector: finds the bits, and the start and the end of packets. It runs
// at 8 times the bit rate and sees both pins inverted.
var edgeDetector = [17]uint16{
	0xc022 | edgeArmDelay<<8, //  0: irq wait 2 [delay]
	0x00c1,                   //  1: jmp pin, 1
	0xc103,                   //  2: irq nowait 3 [1]
	0xc104,                   //  3: irq nowait 4 [1]   (wrap target)
	0x00cc,                   //  4: jmp pin, 12
	0x00cc,                   //  5: jmp pin, 12
	0x00cc,                   //  6: jmp pin, 12
	0x00cc,                   //  7: jmp pin, 12
	0x00cc,                   //  8: jmp pin, 12
	0x00cc,                   //  9: jmp pin, 12        (wrap)
	0xa126,                   // 10: mov x, isr [1]
	0x0040,                   // 11: jmp x--, 0
	0xa1c3,                   // 12: mov isr, null [1]
	0xc004,                   // 13: irq nowait 4
	0x4001,                   // 14: in pins, 1
	0x00ca,                   // 15: jmp pin, 10
	0x0006,                   // 16: jmp 6
}

const (
	edgeWrapTarget = 3
	edgeWrap       = 9
	// edgeArmDelay makes the first sample after our own end of packet see the
	// bus in SE0, despite the delay of the input synchronizers.
	edgeArmDelay = 7
)

// NRZI decoder with bit unstuffing. It runs at the system clock.
var decoder = [10]uint16{
	0xe046, // 0: set y, 6
	0x20c4, // 1: wait 1 irq, 4
	0x0066, // 2: jmp !y, 6
	0x00c7, // 3: jmp pin, 7
	0x0028, // 4: jmp !x, 8
	0x4061, // 5: in null, 1
	0xa029, // 6: mov x, !x
	0x0025, // 7: jmp !x, 5
	0x40e1, // 8: in osr, 1
	0x0081, // 9: jmp y--, 1
}

const (
	decoderWrapTarget = 0
	decoderWrap       = 6
)

// Instructions executed or patched at run time.
const (
	insJmp        = 0x0000
	insSetX0      = 0xe020 // set x, 0
	insMovOSROnes = 0xa0eb // mov osr, ~null
	insIrqClearRx = 0xc040 | irqRxEOP
)
