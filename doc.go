// Package piousb is a USB host driver for the RP2040 that uses its
// programmable I/O (PIO) on two ordinary pins. It needs no other chip, and it
// leaves the native USB port free.
//
// It is a port to TinyGo of the host part of Pico-PIO-USB, by sekigon-gonnoc:
// https://github.com/sekigon-gonnoc/Pico-PIO-USB
//
// The driver runs single USB transactions; package usbhost builds enumeration
// and transfers on top of it:
//
//	piousb.SetSystemClock()
//	usb := piousb.New()
//	if err := usb.Configure(piousb.Config{DP: machine.GPIO16}); err != nil { ... }
//	host := usbhost.New(usb)
//
// Interrupts are disabled during each transaction, for up to 100 µs at full
// speed and 250 µs at low speed.
package piousb

import "errors"

var (
	// ErrClock means that the system clock is not suitable: see SetSystemClock.
	ErrClock = errors.New("piousb: the system clock must be a multiple of 48 MHz")
	// ErrInUse means that the PIO block or the DMA channel is not available.
	ErrInUse = errors.New("piousb: PIO block or DMA channel in use")
	// ErrPins means that the pins do not exist.
	ErrPins = errors.New("piousb: invalid pins")
)
