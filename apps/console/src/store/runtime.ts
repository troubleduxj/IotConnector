import { create } from 'zustand';
import type {
  AlarmEvent,
  ChannelStatus,
  ClientMessage,
  ServerMessage,
  StorageStatus,
  TagValueUpdate,
} from '../shared';
import { apiFetch, fetchWsTicket, gatewayUrl, getToken } from '../api';

/**
 * 网关实时数据 store：WebSocket 连接 + 位号最新值缓存。
 * Console 根壳统一 connect/disconnect；各视图通过细粒度 selector 订阅，避免 100ms 批量推送触发整页重渲染。
 */

type ConnState = 'connecting' | 'live' | 'offline';

interface RuntimeState {
  status: ConnState;
  liveValues: Record<string, TagValueUpdate>;
  channels: Record<string, ChannelStatus>;
  storage: StorageStatus | null;
  lastUpdateTs: number | null;
  /** WS 实时推送的最新告警事件（Dashboard/告警中心订阅后即时刷新） */
  lastAlarmEvent: AlarmEvent | null;
  alarmSeq: number;
  connect: () => void;
  disconnect: () => void;
  write: (tagId: string, value: number | string | boolean) => Promise<{ ok: boolean; error?: string }>;
}

let socket: WebSocket | null = null;
let connecting = false;
let shouldReconnect = false;
let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
let retries = 0;
let connSeq = 0;

function clearReconnectTimer(): void {
  if (reconnectTimer !== null) {
    clearTimeout(reconnectTimer);
    reconnectTimer = null;
  }
}

export const useRuntime = create<RuntimeState>(() => ({
  status: 'connecting',
  liveValues: {},
  channels: {},
  storage: null,
  lastUpdateTs: null,
  lastAlarmEvent: null,
  alarmSeq: 0,

  connect: () => {
    shouldReconnect = true;
    if (socket || connecting) return;
    clearReconnectTimer();
    void openSocketWithTicket();
  },

  disconnect: () => {
    shouldReconnect = false;
    connecting = false;
    connSeq += 1;
    retries = 0;
    clearReconnectTimer();
    const current = socket;
    socket = null;
    if (current) {
      current.onopen = null;
      current.onmessage = null;
      current.onclose = null;
      current.onerror = null;
      try {
        current.close();
      } catch {
        // ignore close errors on already-closing sockets
      }
    }
    useRuntime.setState({
      status: 'offline',
      liveValues: {},
      channels: {},
      storage: null,
      lastUpdateTs: null,
      lastAlarmEvent: null,
    });
  },

  write: async (tagId, value) => {
    try {
      const res = await apiFetch(`/api/tags/${encodeURIComponent(tagId)}/write`, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ value }),
      });
      const body = (await res.json().catch(() => ({}))) as { ok?: boolean; error?: string };
      return { ok: res.ok && body.ok !== false, error: body.error ?? (!res.ok ? `HTTP ${res.status}` : undefined) };
    } catch (e) {
      return { ok: false, error: String(e) };
    }
  },
}));

// B9：会话令牌不再放进 WebSocket URL（会进代理与访问日志）。先用 Authorization 头换一张
// 30 秒有效、只能用一次的票据，再用 ?ticket= 建连。网关不支持该接口时回退到 ?token=。
async function openSocketWithTicket(): Promise<void> {
  if (!shouldReconnect || socket || connecting) return;
  connecting = true;
  const seq = (connSeq += 1);
  useRuntime.setState({ status: 'connecting' });

  try {
    const wsProto = location.protocol === 'https:' ? 'wss' : 'ws';
    const wsURL = new URL(gatewayUrl('/ws'), location.origin);
    wsURL.protocol = wsProto;
    const ticket = await fetchWsTicket();

    // 异步换票期间若已登出或被新一轮建连取代，直接中止，避免泄露孤立连接或触发 InvalidStateError
    if (!shouldReconnect || seq !== connSeq) {
      connecting = false;
      return;
    }

    if (ticket) {
      wsURL.searchParams.set('ticket', ticket);
    } else {
      const token = getToken();
      if (token) wsURL.searchParams.set('token', token);
    }

    const ws = new WebSocket(wsURL.toString());
    socket = ws;
    connecting = false;

    ws.onopen = () => {
      if (socket !== ws || seq !== connSeq) {
        ws.close();
        return;
      }
      retries = 0;
      useRuntime.setState({ status: 'live' });
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'subscribe' } satisfies ClientMessage));
      }
    };

    ws.onmessage = (ev: MessageEvent<string>) => {
      if (socket !== ws) return;
      let msg: ServerMessage;
      try {
        msg = JSON.parse(ev.data) as ServerMessage;
      } catch {
        return;
      }
      switch (msg.type) {
        case 'hello': {
          const channels: Record<string, ChannelStatus> = {};
          for (const c of msg.channels) channels[c.id] = c;
          useRuntime.setState({ channels, storage: msg.storage });
          break;
        }
        case 'tags-batch': {
          const patch: Record<string, TagValueUpdate> = {};
          for (const v of msg.values) patch[v.id] = v;
          useRuntime.setState((s) => ({
            liveValues: { ...s.liveValues, ...patch },
            lastUpdateTs: Date.now(),
          }));
          break;
        }
        case 'channel-status':
          useRuntime.setState((s) => ({
            channels: { ...s.channels, [msg.status.id]: msg.status },
          }));
          break;
        case 'storage-status':
          useRuntime.setState({ storage: msg.status });
          break;
        case 'alarm':
          useRuntime.setState((s) => ({ lastAlarmEvent: msg.event, alarmSeq: s.alarmSeq + 1 }));
          break;
        default:
          break;
      }
    };

    ws.onclose = () => {
      if (socket === ws) {
        socket = null;
      }
      if (!shouldReconnect || seq !== connSeq) return;
      useRuntime.setState({ status: 'offline' });
      retries += 1;
      clearReconnectTimer();
      reconnectTimer = setTimeout(() => {
        reconnectTimer = null;
        void openSocketWithTicket();
      }, Math.min(5000, 500 * retries));
    };

    ws.onerror = () => {
      if (ws.readyState === WebSocket.CONNECTING || ws.readyState === WebSocket.OPEN) {
        ws.close();
      }
    };
  } catch {
    connecting = false;
    if (!shouldReconnect || seq !== connSeq) return;
    useRuntime.setState({ status: 'offline' });
    retries += 1;
    clearReconnectTimer();
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      void openSocketWithTicket();
    }, Math.min(5000, 500 * retries));
  }
}
