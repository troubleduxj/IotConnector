import { describe, expect, it } from 'vitest';
import { computeCycleUtilization } from '../src/views/AcquisitionScheduler';

describe('computeCycleUtilization', () => {
  it('正常在线通道按 avgCycleMs / pollIntervalMs 计算利用率并按 50%/80% 分色', () => {
    const ok = computeCycleUtilization({ enabled: true, state: 'online', pollIntervalMs: 1000, avgCycleMs: 120 });
    expect(ok.ratio).toBeCloseTo(0.12);
    expect(ok.colorClass).toBe('bg-indigo-500');

    const high = computeCycleUtilization({ enabled: true, state: 'online', pollIntervalMs: 1000, avgCycleMs: 650 });
    expect(high.ratio).toBeCloseTo(0.65);
    expect(high.colorClass).toBe('bg-amber-400');

    const saturated = computeCycleUtilization({ enabled: true, state: 'online', pollIntervalMs: 1000, avgCycleMs: 920 });
    expect(saturated.ratio).toBeCloseTo(0.92);
    expect(saturated.colorClass).toBe('bg-rose-500');
  });

  it('离线或报错的启用通道标红，停用通道置灰', () => {
    const offline = computeCycleUtilization({ enabled: true, state: 'error', pollIntervalMs: 1000, avgCycleMs: 0 });
    expect(offline.colorClass).toBe('bg-rose-500');
    expect(offline.ratio).toBe(1);

    const disabled = computeCycleUtilization({ enabled: false, state: 'disabled', pollIntervalMs: 1000 });
    expect(disabled.colorClass).toBe('bg-slate-300');
    expect(disabled.ratio).toBe(0);
  });
});
