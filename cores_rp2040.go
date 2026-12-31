//go:build rp2040 && scheduler.cores

package piousb

// Transactions are protected from the frame interrupt by disabling interrupts,
// which does nothing for the other core. Build with -scheduler=tasks, the
// default for the RP2040.
var _ = piousb_does_not_support_scheduler_cores
