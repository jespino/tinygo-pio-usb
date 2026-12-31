//go:build rp2040

package piousb

import (
	"device/rp"
	"runtime/interrupt"
)

const crystal = 12_000_000

// SetSystemClock changes the system clock from the 200 MHz of TinyGo to
// 192 MHz, which can be divided exactly to get the USB frequencies.
//
// Call it at the start of main. TinyGo does not know about the change, so UART,
// SPI, I2C and PWM frequencies become 4% lower than requested. The timer, and so
// package time, and the native USB port have their own clocks and are not
// affected.
func SetSystemClock() {
	mask := interrupt.Disable()
	defer interrupt.Restore(mask)

	// Run from the crystal while the PLL is stopped.
	rp.CLOCKS.CLK_SYS_CTRL.ClearBits(rp.CLOCKS_CLK_SYS_CTRL_SRC_Msk)
	for rp.CLOCKS.CLK_SYS_SELECTED.Get()&1 == 0 {
	}
	rp.PLL_SYS.PWR.Set(rp.PLL_SYS_PWR_PD | rp.PLL_SYS_PWR_VCOPD | rp.PLL_SYS_PWR_POSTDIVPD)
	rp.PLL_SYS.CS.Set(1)          // reference divider
	rp.PLL_SYS.FBDIV_INT.Set(128) // 12 MHz * 128 = 1536 MHz
	rp.PLL_SYS.PWR.ClearBits(rp.PLL_SYS_PWR_PD | rp.PLL_SYS_PWR_VCOPD)
	for rp.PLL_SYS.CS.Get()&rp.PLL_SYS_CS_LOCK == 0 {
	}
	rp.PLL_SYS.PRIM.Set(4<<rp.PLL_SYS_PRIM_POSTDIV1_Pos | 2<<rp.PLL_SYS_PRIM_POSTDIV2_Pos)
	rp.PLL_SYS.PWR.ClearBits(rp.PLL_SYS_PWR_POSTDIVPD)
	rp.CLOCKS.CLK_SYS_CTRL.SetBits(1) // back to the PLL
	for rp.CLOCKS.CLK_SYS_SELECTED.Get()&2 == 0 {
	}
}

// systemClock returns the frequency of the system PLL.
func systemClock() uint32 {
	prim := rp.PLL_SYS.PRIM.Get()
	div1 := prim & rp.PLL_SYS_PRIM_POSTDIV1_Msk >> rp.PLL_SYS_PRIM_POSTDIV1_Pos
	div2 := prim & rp.PLL_SYS_PRIM_POSTDIV2_Msk >> rp.PLL_SYS_PRIM_POSTDIV2_Pos
	ref := rp.PLL_SYS.CS.Get() & 0x3f
	if div1 == 0 || div2 == 0 || ref == 0 {
		return 0
	}
	return crystal / ref * (rp.PLL_SYS.FBDIV_INT.Get() & 0xfff) / (div1 * div2)
}
