// Runs the firmware of ./firmware in an emulated RP2040, connected to an
// emulated USB device. See README.md.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { isMainThread, parentPort, Worker, workerData } from 'node:worker_threads';
import { ConsoleLogger, LogLevel, RP2040 } from 'rp2040js';
import { PIO } from './pio.js';
import { USBDevice } from './usbdevice.js';

const DP = 16, DM = 17, CLOCK = 192e6;

const scenarios = {
  'full speed': {},
  'full speed, slow answers': { delay: 7 },
  'full speed, fast answers': { delay: 2 },
  'full speed, clock +0.25%': { ppm: 2500 },
  'full speed, clock -0.25%': { ppm: -2500 },
  'full speed, errors': { naks: 2, loseAcks: 2, corrupt: 2, ignore: 2 },
  'low speed': { lowSpeed: true },
  'low speed, slow answers': { lowSpeed: true, delay: 7 },
  'low speed, clock +1.5%': { lowSpeed: true, ppm: 15000 },
  'low speed, clock -1.5%': { lowSpeed: true, ppm: -15000 },
  'low speed, errors': { lowSpeed: true, naks: 2, loseAcks: 2, corrupt: 2, ignore: 2 },
};

function loadELF(mcu, elf) {
  const v = new DataView(elf.buffer, elf.byteOffset, elf.length);
  const phoff = v.getUint32(28, true), size = v.getUint16(42, true), count = v.getUint16(44, true);
  for (let p = phoff; p < phoff + size * count; p += size) {
    const [type, offset, , paddr, filesz] = [0, 4, 8, 12, 16].map((o) => v.getUint32(p + o, true));
    if (type === 1 && filesz && paddr >>> 24 === 0x10) mcu.flash.set(elf.subarray(offset, offset + filesz), paddr & 0xffffff);
  }
}

function simulate(elf, options) {
  const mcu = new RP2040();
  mcu.logger = new ConsoleLogger(LogLevel.Error, false);
  const pio = new PIO(mcu, 0);
  mcu.pio[0] = mcu.peripherals[0x50200] = pio;
  loadELF(mcu, elf);
  mcu.core.VTOR = 0x10000100;
  mcu.core.SP = mcu.readUint32(0x10000100);
  mcu.core.PC = mcu.readUint32(0x10000104) & ~1;

  const usb = new USBDevice({ ...options, clock: CLOCK });
  const ns = 1e9 / CLOCK;
  const dp = mcu.gpio[DP], dm = mcu.gpio[DM];
  let output = '', done = false;
  mcu.uart[0].onByte = (b) => {
    output += String.fromCharCode(b);
    if (b !== 10) return;
    if (output.endsWith('UNPLUG\r\n')) usb.attached = false;
    if (/^(PASS|FAIL)[^\n]*\n$/m.test(output)) done = true;
  };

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
  while (!done && mcu.clock.nanos < 3e9) {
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
  return { ok: /^PASS/m.test(output) && !errors.length, output, errors, stats: usb.stats };
}

if (!isMainThread) {
  parentPort.postMessage(simulate(Buffer.from(workerData.elf), workerData.options));
} else {
  const root = join(dirname(fileURLToPath(import.meta.url)), '..');
  const dir = mkdtempSync(join(tmpdir(), 'piousb-'));
  const file = join(dir, 'test.elf');
  execFileSync('tinygo', ['build', '-target=pico', '-serial=uart', `-opt=${process.env.OPT ?? 2}`, '-o', file, './emulator/firmware'],
    { cwd: root, stdio: 'inherit' });
  const elf = readFileSync(file);
  rmSync(dir, { recursive: true });

  const filter = process.argv[2] ?? '';
  const names = Object.keys(scenarios).filter((n) => n.includes(filter));
  let failed = 0;
  const run = async () => {
    for (let name; (name = names.shift()); ) {
      const result = await new Promise((resolve) => {
        const w = new Worker(new URL(import.meta.url), { workerData: { elf, options: scenarios[name] } });
        w.once('message', resolve);
        w.once('error', (e) => resolve({ ok: false, output: '', errors: [e.stack], stats: {} }));
      });
      const { stats } = result;
      console.log(`${result.ok ? 'ok  ' : 'FAIL'} ${name}: ${stats.packets} packets, ${stats.frames} frames, ` +
        `ACK after ${stats.minAck?.toFixed(1)} to ${stats.maxAck?.toFixed(1)} bits`);
      if (!result.ok || process.env.VERBOSE) console.log(result.output, result.errors.slice(0, 15).join('\n'));
      if (!result.ok) failed++;
    }
  };
  await Promise.all([run(), run(), run(), run()]);
  process.exit(failed ? 1 : 0);
}
