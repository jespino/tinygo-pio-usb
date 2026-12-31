// Tests the driver with the firmware of ./firmware. See README.md.
import { isMainThread, parentPort, Worker, workerData } from 'node:worker_threads';
import { build, CLOCK, simulate } from './simulate.js';
import { USBDevice } from './usbdevice.js';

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

if (!isMainThread) {
  const usb = new USBDevice({ ...workerData.options, clock: CLOCK });
  const result = simulate(Buffer.from(workerData.elf), usb, {
    pin: 16,
    done: (output) => {
      if (output.endsWith('UNPLUG\r\n')) usb.attached = false;
      return /^(PASS|FAIL)[^\n]*\n$/m.test(output);
    },
  });
  parentPort.postMessage({ ...result, ok: /^PASS/m.test(result.output) && !result.errors.length });
} else {
  const elf = build('pico', 'uart', './emulator/firmware');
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
