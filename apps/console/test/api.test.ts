import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiError, clearChannelFrames, deleteAlarm, updateChannel } from '../src/api';

describe('api client hardening', () => {
  const originalFetch = globalThis.fetch;

  afterEach(() => {
    globalThis.fetch = originalFetch;
  });

  it('throws ApiError with server error message on non-2xx responses', async () => {
    globalThis.fetch = vi.fn(async () =>
      new Response(JSON.stringify({ ok: false, error: 'insufficient role' }), {
        status: 403,
        headers: { 'content-type': 'application/json' },
      }),
    ) as unknown as typeof fetch;

    await expect(deleteAlarm('alm-1')).rejects.toMatchObject({
      name: 'ApiError',
      status: 403,
      message: 'insufficient role',
    });
  });

  it('encodes path parameters with encodeURIComponent', async () => {
    const spy = vi.fn(async () =>
      new Response(JSON.stringify({ id: 'a/b', name: 'X' }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    );
    globalThis.fetch = spy as unknown as typeof fetch;

    await updateChannel('ch/1?x=2', { name: 'X' });
    expect(spy).toHaveBeenCalledTimes(1);
    const [calledUrl] = spy.mock.calls[0] as unknown as [string];
    expect(calledUrl).toBe('/api/channels/ch%2F1%3Fx%3D2');
  });

  it('clearChannelFrames uses HTTP DELETE instead of GET ?clear=1', async () => {
    const spy = vi.fn(async () => new Response(JSON.stringify({ ok: true }), { status: 200 }));
    globalThis.fetch = spy as unknown as typeof fetch;

    await clearChannelFrames('ch-1');
    const [calledUrl, init] = spy.mock.calls[0] as unknown as [string, RequestInit];
    expect(calledUrl).toBe('/api/channels/ch-1/frames');
    expect(init?.method).toBe('DELETE');
    expect(ApiError).toBeDefined();
  });
});
