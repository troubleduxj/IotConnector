import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances: FakeWebSocket[] = [];

  url: string;
  readyState = FakeWebSocket.CONNECTING;
  sent: string[] = [];
  closed = false;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  send(data: string): void {
    if (this.readyState !== FakeWebSocket.OPEN) {
      throw new Error('InvalidStateError: Still in CONNECTING state');
    }
    this.sent.push(data);
  }

  close(): void {
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
    this.onclose?.();
  }

  open(): void {
    this.readyState = FakeWebSocket.OPEN;
    this.onopen?.();
  }
}

describe('useRuntime WebSocket lifecycle', () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('location', { protocol: 'http:', origin: 'http://localhost:3000', port: '3000' });
    vi.stubGlobal('localStorage', {
      getItem: () => 'fake-token',
      setItem: () => {},
      removeItem: () => {},
    });
    vi.stubGlobal('window', {
      dispatchEvent: () => true,
    });
    vi.stubGlobal('fetch', vi.fn(async () => ({
      ok: true,
      status: 200,
      json: async () => ({ ticket: 'ws-ticket-1' }),
    })));
  });

  afterEach(async () => {
    const { useRuntime } = await import('../src/store/runtime');
    useRuntime.getState().disconnect();
    vi.unstubAllGlobals();
    vi.resetModules();
  });

  it('并发调用 connect() 只建立一条 WebSocket 且不会触发 InvalidStateError', async () => {
    const { useRuntime } = await import('../src/store/runtime');
    // 模拟 React 19 StrictMode 或多视图同时触发 connect()
    useRuntime.getState().connect();
    useRuntime.getState().connect();
    await new Promise((r) => setTimeout(r, 20));

    expect(FakeWebSocket.instances).toHaveLength(1);
    const ws = FakeWebSocket.instances[0];
    expect(ws.url).toContain('ticket=ws-ticket-1');

    ws.open();
    expect(ws.sent).toHaveLength(1);
    expect(JSON.parse(ws.sent[0])).toEqual({ type: 'subscribe' });
    expect(useRuntime.getState().status).toBe('live');
  });

  it('disconnect() 关闭连接并阻止登出后重连', async () => {
    const { useRuntime } = await import('../src/store/runtime');
    useRuntime.getState().connect();
    await new Promise((r) => setTimeout(r, 20));
    expect(FakeWebSocket.instances).toHaveLength(1);

    useRuntime.getState().disconnect();
    expect(FakeWebSocket.instances[0].closed).toBe(true);
    expect(useRuntime.getState().status).toBe('offline');
  });
});
