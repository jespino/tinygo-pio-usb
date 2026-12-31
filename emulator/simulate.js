// Runs firmware in an emulated RP2040, connected to an emulated USB device.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { ConsoleLogger, LogLevel, RP2040 } from 'rp2040js';
import { PIO } from './pio.js';

export const CLOCK = 192e6;

function loadELF(mcu, elf) {
  const v = new DataView(elf.buffer, elf.byteOffset, elf.length);
  const phoff = v.getUint32(28, true), size = v.getUint16(42, true), count = v.getUint16(44, true);
  for (let p = phoff; p < phoff + size * count; p += size) {
    const [type, offset, , paddr, filesz] = [0, 4, 8, 12, 16].map((o) => v.getUint32(p + o, true));
    if (type === 1 && filesz && paddr >>> 24 === 0x10) mcu.flash.set(elf.subarray(offset, offset + filesz), paddr & 0xffffff);
  }
}

// simulate runs until done(output) returns true. setup can add more devices.
export function simulate(elf, usb, { pin, done: isDone, setup, limit = 3 }) {
  const DP = pin, DM = pin + 1;
  const mcu = new RP2040();
  mcu.logger = new ConsoleLogger(LogLevel.Error, false);
  const pio = new PIO(mcu, 0);
  mcu.pio[0] = mcu.peripherals[0x50200] = pio;
  loadELF(mcu, elf);
  mcu.core.VTOR = 0x10000100;
  mcu.core.SP = mcu.readUint32(0x10000100);
  mcu.core.PC = mcu.readUint32(0x10000104) & ~1;
  // rp2040js keeps the Thumb bit of the vector in PC, which breaks jump tables
  // in interrupt handlers.
  const enter = mcu.core.exceptionEntry;
  mcu.core.exceptionEntry = function (n) {
    enter.call(this, n);
    this.PC &= ~1;
  };

  const ns = 1e9 / CLOCK;
  const dp = mcu.gpio[DP], dm = mcu.gpio[DM];
  let output = '', done = false;
  mcu.uart[0].onByte = (b) => {
    output += String.fromCharCode(b);
    if (b === 10) done = isDone(output);
  };
  const tick = setup?.(mcu, () => { done = true; });

  let key = -1, host = null, last = '', inputs = 0;
  const [jp, jm] = usb.lowSpeed ? [false, true] : [true, false];
  const step = () => {
    // Evaluate the pins only when something changes, for speed.
    const k = (pio.pinValues >> DP & 3) | (pio.pinDirections >> DP & 3) << 2 | (dp.ctrl & 0xffff) << 4 ^ (dm.ctrl & 0xffff) << 9;
    if (k !== key) {
      key = k;
      // The pins enter and leave reset one after the other.
      const p = dp.outputEnable ? dp.outputValue : jp, m = dm.outputEnable ? dm.outputValue : jm;
      if (!dp.outputEnable && !dm.outputEnable) host = null;
      else if (p === m) host = p ? '1' : '0';
      else host = p === jp ? 'J' : 'K';
    }
    const line = usb.step(host);
    if (line !== last) {
      last = line;
      dp.setInputValue(line === '1' || (line === 'J' ? jp : line === 'K' ? jm : false));
      dm.setInputValue(line === '1' || (line === 'J' ? jm : line === 'K' ? jp : false));
    }
    inputs = +dp.inputValue << DP | +dm.inputValue << DM;
    pio.step(inputs);
  };

  let quiet = 0;
  let polled = 0;
  while (!done && mcu.clock.nanos < limit * 1e9) {
    if (tick && mcu.clock.nanos - polled > 1e6) {
      polled = mcu.clock.nanos;
      tick(output);
    }
    if (mcu.core.waiting) {
      const next = mcu.clock.nanosToNextAlarm;
      if (quiet > 8 && pio.quiet && usb.wave === null && !usb.waitingAck && mcu.clock.nextAlarm) {
        usb.now += Math.max(0, Math.round(next / ns) - 1); // nothing happens: skip the time
        mcu.clock.tick(next);
        quiet = 0;
      } else {
        step();
        mcu.clock.tick(ns);
        quiet++;
      }
      continue;
    }
    quiet = 0;
    const cycles = mcu.core.executeInstruction();
    for (let i = 0; i < cycles; i++) step();
    mcu.clock.tick(cycles * ns);
  }
  const errors = [...usb.errors, ...pio.errors];
  if (!done) errors.push(`no result; PC=${mcu.core.PC.toString(16)}`);
  return { output, errors, stats: usb.stats };
}

// build compiles a program of this module with TinyGo.
export function build(target, serial, path) {
  const root = join(dirname(fileURLToPath(import.meta.url)), '..');
  const dir = mkdtempSync(join(tmpdir(), 'piousb-'));
  const file = join(dir, 'test.elf');
  execFileSync('tinygo', ['build', `-target=${target}`, `-serial=${serial}`, `-opt=${process.env.OPT ?? 'z'}`, '-o', file, path],
    { cwd: root, stdio: 'inherit' });
  const elf = readFileSync(file);
  rmSync(dir, { recursive: true });
  return elf;
}
