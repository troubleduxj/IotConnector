import React, { useEffect, useMemo, useState } from 'react';
import {
  fetchAlarms, fetchConfig, fetchShadow, writeTagValue, createAlarm, updateAlarm, deleteAlarm,
  type AlarmRule, type GatewayChannel, type GatewayTag, type TagShadow,
} from '../api';
import { useRuntime } from '../store/runtime';
import { useI18n } from '../i18n';
import { useAuth, ROLE_MIN_HINT } from '../auth';
import { alarmKindColorCls } from '../components/alarmKind';
import { toast } from '../components/Toast';
import { Modal, Button } from '../components/ui';
import {
  Search, Send, X, Bell, Trash2, Check, Loader2, Copy, LineChart, ExternalLink,
  ArrowUp, ArrowDown, ArrowUpDown, ChevronLeft, ChevronRight,
} from 'lucide-react';

/**
 * 在线参数诊断（PRD M5）：真实位号表 + 筛选/排序/分页 + WS 实时值 + 类型感知写入 + 告警规则管理 + 跨页深链。
 */

function formatShadowValue(v: number | string | boolean): string {
  if (typeof v === 'boolean') return v ? 'TRUE' : 'FALSE';
  if (typeof v === 'number') {
    if (!Number.isFinite(v)) return '—';
    if (Number.isInteger(v)) return String(v);
    return Number(v.toFixed(4)).toString();
  }
  return String(v);
}

type WriteTarget = { tag: GatewayTag };
type AlarmTarget = { tag: GatewayTag };
type SortKey = 'channel' | 'name' | 'address' | 'dataType';

export default function Diagnose() {
  const { t } = useI18n();
  const { can } = useAuth();
  const canWrite = can('operator');
  const canEditAlarms = can('engineer');
  const [channels, setChannels] = useState<GatewayChannel[]>([]);
  const [tags, setTags] = useState<GatewayTag[]>([]);
  const [searchTerm, setSearchTerm] = useState('');
  const [channelFilter, setChannelFilter] = useState('All');
  const [qualityFilter, setQualityFilter] = useState<'All' | 'Good' | 'Uncertain' | 'Bad'>('All');
  const [sort, setSort] = useState<{ key: SortKey; dir: 'asc' | 'desc' } | null>(null);
  const [page, setPage] = useState(1);
  const pageSize = 25;

  const liveValues = useRuntime((s) => s.liveValues);
  const status = useRuntime((s) => s.status);
  const connect = useRuntime((s) => s.connect);

  const [writeTarget, setWriteTarget] = useState<WriteTarget | null>(null);
  const [writeValue, setWriteValue] = useState('');
  const [writeBusy, setWriteBusy] = useState(false);
  const [writeResult, setWriteResult] = useState<{ ok: boolean; msg: string } | null>(null);

  const [alarmTarget, setAlarmTarget] = useState<AlarmTarget | null>(null);
  const [alarmRules, setAlarmRules] = useState<AlarmRule[]>([]);
  const [alarmKind, setAlarmKind] = useState<'high' | 'low'>('high');
  const [alarmThreshold, setAlarmThreshold] = useState('');
  const [alarmHyst, setAlarmHyst] = useState('0.2');
  const [alarmBusy, setAlarmBusy] = useState(false);

  const loadTags = (): void => {
    fetchConfig()
      .then((cfg) => {
        setChannels(cfg.channels ?? []);
        setTags(cfg.tags ?? []);
      })
      .catch(() => setTags([]));
  };

  useEffect(() => {
    connect();
    loadTags();
  }, [connect]);

  const channelNameById = useMemo(
    () => new Map(channels.map((c) => [c.id, c.name])),
    [channels],
  );
  const chLabel = (id: string): string => channelNameById.get(id) ?? id;

  // 设备影子
  const [shadows, setShadows] = useState<TagShadow[]>([]);
  const [shadowPending, setShadowPending] = useState(0);
  const [shadowSearch, setShadowSearch] = useState('');

  const loadShadow = (): void => {
    fetchShadow().then((d) => { setShadows(d.shadows); setShadowPending(d.pending); }).catch(() => undefined);
  };

  useEffect(() => {
    loadShadow();
    const timer = setInterval(loadShadow, 3000);
    return () => clearInterval(timer);
  }, []);

  const filteredShadows = useMemo(
    () => shadows.filter((s) =>
      s.name.toLowerCase().includes(shadowSearch.toLowerCase()) ||
      s.channel.toLowerCase().includes(shadowSearch.toLowerCase()) ||
      chLabel(s.channel).toLowerCase().includes(shadowSearch.toLowerCase())),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [shadows, shadowSearch, channelNameById],
  );

  const loadAlarmRules = (): void => {
    fetchAlarms().then((d) => setAlarmRules(d.rules)).catch(() => setAlarmRules([]));
  };

  const filteredTags = useMemo(() => {
    const q = searchTerm.trim().toLowerCase();
    const list = tags.filter((tg) => {
      if (channelFilter !== 'All' && tg.channelId !== channelFilter) return false;
      if (qualityFilter !== 'All') {
        const liveQ = liveValues[tg.id]?.quality ?? 'Uncertain';
        if (liveQ !== qualityFilter) return false;
      }
      if (!q) return true;
      return (
        tg.name.toLowerCase().includes(q) ||
        tg.address.toLowerCase().includes(q) ||
        tg.channelId.toLowerCase().includes(q) ||
        chLabel(tg.channelId).toLowerCase().includes(q)
      );
    });
    if (!sort) return list;
    return [...list].sort((a, b) => {
      const av = sort.key === 'channel' ? chLabel(a.channelId) : a[sort.key];
      const bv = sort.key === 'channel' ? chLabel(b.channelId) : b[sort.key];
      const cmp = av.localeCompare(bv, undefined, { numeric: true, sensitivity: 'base' });
      return sort.dir === 'asc' ? cmp : -cmp;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tags, searchTerm, channelFilter, qualityFilter, sort, channelNameById, liveValues]);

  const totalPages = Math.max(1, Math.ceil(filteredTags.length / pageSize));
  const safePage = Math.min(page, totalPages);
  const pagedTags = useMemo(
    () => filteredTags.slice((safePage - 1) * pageSize, safePage * pageSize),
    [filteredTags, safePage],
  );

  useEffect(() => {
    setPage(1);
  }, [searchTerm, channelFilter, qualityFilter]);

  const toggleSort = (key: SortKey): void => {
    setSort((prev) => {
      if (!prev || prev.key !== key) return { key, dir: 'asc' };
      if (prev.dir === 'asc') return { key, dir: 'desc' };
      return null;
    });
  };

  const renderSortIcon = (key: SortKey): React.JSX.Element => {
    if (sort?.key !== key) return <ArrowUpDown className="w-3 h-3 opacity-45" />;
    return sort.dir === 'asc' ? <ArrowUp className="w-3 h-3 text-indigo-600 dark:text-indigo-400" /> : <ArrowDown className="w-3 h-3 text-indigo-600 dark:text-indigo-400" />;
  };

  const openWrite = (tag: GatewayTag): void => {
    const current = liveValues[tag.id]?.value;
    setWriteTarget({ tag });
    setWriteValue(typeof current === 'boolean' ? String(current) : typeof current === 'number' ? String(current) : '');
    setWriteResult(null);
  };

  const submitWrite = async (): Promise<void> => {
    if (!writeTarget) return;
    const { tag } = writeTarget;
    let value: number | string | boolean = writeValue;
    if (tag.dataType === 'Bool') {
      value = writeValue.trim().toLowerCase() === 'true' || writeValue === '1';
    } else if (tag.dataType !== 'String') {
      value = Number(writeValue);
      if (Number.isNaN(value)) {
        setWriteResult({ ok: false, msg: t('diag.invalidNumber') });
        return;
      }
    }
    setWriteBusy(true);
    const result = await writeTagValue(tag.id, value);
    setWriteBusy(false);
    setWriteResult(
      result.ok
        ? { ok: true, msg: t('diag.writeSent', { name: tag.name, value: String(value) }) }
        : { ok: false, msg: t('diag.writeFailed', { error: result.error ?? 'unknown' }) },
    );
  };

  const openAlarms = (tag: GatewayTag): void => {
    setAlarmTarget({ tag });
    setAlarmThreshold('');
    setAlarmKind('high');
    loadAlarmRules();
  };

  const tagRules = alarmRules.filter((r) => r.tagId === alarmTarget?.tag.id);

  const submitAlarm = async (): Promise<void> => {
    if (!alarmTarget || !alarmThreshold) return;
    const threshold = Number(alarmThreshold);
    if (Number.isNaN(threshold)) return;
    setAlarmBusy(true);
    try {
      await createAlarm({
        tagId: alarmTarget.tag.id,
        kind: alarmKind,
        threshold,
        hysteresis: Number(alarmHyst) || 0,
        enabled: true,
        message: `${alarmTarget.tag.name} ${alarmKind === 'high' ? '>' : '<'} ${threshold}`,
      });
      loadAlarmRules();
      setAlarmThreshold('');
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setAlarmBusy(false);
    }
  };

  const qualityCell = (tag: GatewayTag): { label: string; textCls: string; dotCls: string } => {
    const live = liveValues[tag.id];
    const q = live?.quality ?? 'Uncertain';
    if (q === 'Good') return { label: t('diag.quality.good'), textCls: 'text-emerald-700 dark:text-emerald-400', dotCls: 'bg-emerald-500' };
    if (q === 'Bad') return { label: t('diag.quality.bad'), textCls: 'text-rose-700 dark:text-rose-400', dotCls: 'bg-rose-500' };
    return { label: t('diag.quality.uncertain'), textCls: 'text-amber-700 dark:text-amber-300', dotCls: 'bg-amber-400' };
  };

  const formatLive = (tag: GatewayTag): string => {
    const live = liveValues[tag.id];
    if (!live) return '—';
    const v = live.value;
    if (typeof v === 'boolean') return v ? 'TRUE' : 'FALSE';
    if (typeof v === 'number') return Number.isInteger(v) ? v.toLocaleString() : v.toFixed(2);
    return String(v);
  };

  return (
    <div className="space-y-6 relative">
      <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
        <div className="px-4 md:px-6 py-4 border-b border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50 flex flex-wrap justify-between items-center gap-3">
          <div className="flex flex-wrap items-center gap-2 flex-1 min-w-[220px]">
            <div className="relative w-full sm:w-64">
              <Search className="w-4 h-4 absolute left-3 top-1/2 -translate-y-1/2 text-slate-400" />
              <input
                type="text"
                aria-label={t('diag.filterPlaceholder')}
                placeholder={t('diag.filterPlaceholder')}
                className="w-full pl-9 pr-4 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                value={searchTerm}
                onChange={(e) => setSearchTerm(e.target.value)}
              />
            </div>
            <select
              aria-label={t('diag.col.channel')}
              value={channelFilter}
              onChange={(e) => setChannelFilter(e.target.value)}
              className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 rounded-md text-xs"
            >
              <option value="All">{t('hist.selector.allChannels')}</option>
              {channels.map((c) => (
                <option key={c.id} value={c.id}>{c.name}</option>
              ))}
            </select>
            <select
              aria-label={t('diag.col.quality')}
              value={qualityFilter}
              onChange={(e) => setQualityFilter(e.target.value as 'All' | 'Good' | 'Uncertain' | 'Bad')}
              className="px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 rounded-md text-xs"
            >
              <option value="All">{t('diag.col.quality')}：{t('dev.filter.all')}</option>
              <option value="Good">{t('diag.quality.good')}</option>
              <option value="Uncertain">{t('diag.quality.uncertain')}</option>
              <option value="Bad">{t('diag.quality.bad')}</option>
            </select>
          </div>
          <div className="flex items-center gap-2 text-xs font-medium text-slate-600 dark:text-slate-300 shrink-0">
            <span
              className={`w-2 h-2 rounded-full ${
                status === 'live' ? 'bg-emerald-500 animate-pulse' : status === 'connecting' ? 'bg-amber-400 animate-pulse' : 'bg-rose-500'
              }`}
            />
            {status === 'live' ? t('diag.liveCount', { n: tags.length }) : status === 'connecting' ? t('diag.connecting') : t('diag.offline')}
          </div>
        </div>

        <div className="overflow-x-auto">
          <table className="w-full min-w-[780px] text-left border-collapse">
            <thead>
              <tr className="bg-slate-50 dark:bg-slate-800/60 text-slate-500 dark:text-slate-400 text-[11px] font-bold tracking-wider">
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800">
                  <button type="button" onClick={() => toggleSort('channel')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                    {t('diag.col.channel')} {renderSortIcon('channel')}
                  </button>
                </th>
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800">
                  <button type="button" onClick={() => toggleSort('name')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                    {t('diag.col.tag')} {renderSortIcon('name')}
                  </button>
                </th>
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800">
                  <button type="button" onClick={() => toggleSort('address')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                    {t('diag.col.address')} {renderSortIcon('address')}
                  </button>
                </th>
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800">{t('diag.col.value')}</th>
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800">
                  <button type="button" onClick={() => toggleSort('dataType')} className="inline-flex items-center gap-1 hover:text-slate-800 dark:hover:text-slate-100">
                    {t('diag.col.type')} {renderSortIcon('dataType')}
                  </button>
                </th>
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800">{t('diag.col.quality')}</th>
                <th className="px-4 md:px-6 py-3 border-b border-slate-200 dark:border-slate-800 text-right">{t('diag.col.actions')}</th>
              </tr>
            </thead>
            <tbody className="text-sm text-slate-600 dark:text-slate-300">
              {pagedTags.map((tag) => {
                const q = qualityCell(tag);
                return (
                  <tr key={tag.id} className="border-b border-slate-100 dark:border-slate-800 hover:bg-slate-50 dark:hover:bg-slate-800/50 transition-colors">
                    <td className="px-4 md:px-6 py-3 text-xs">
                      <button
                        type="button"
                        onClick={() => { window.location.hash = `/devices/${encodeURIComponent(tag.channelId)}?mode=view`; }}
                        className="inline-flex items-center gap-1 font-medium text-slate-700 dark:text-slate-200 hover:text-indigo-600 dark:hover:text-indigo-400 transition-colors"
                        title={`打开通道 ${chLabel(tag.channelId)} (${tag.channelId})`}
                      >
                        <span>{chLabel(tag.channelId)}</span>
                        <ExternalLink className="w-3 h-3 text-slate-400" />
                      </button>
                    </td>
                    <td className="px-4 md:px-6 py-3 font-mono font-medium text-slate-900 dark:text-slate-100">
                      {tag.name}
                      {tag.unit && <span className="ml-1 text-slate-500 dark:text-slate-400 text-[11px]">{tag.unit}</span>}
                    </td>
                    <td className="px-4 md:px-6 py-3 font-mono text-xs text-slate-600 dark:text-slate-400">{tag.address}</td>
                    <td className="px-4 md:px-6 py-3 font-semibold text-slate-800 dark:text-slate-100 font-mono tabular-nums">{formatLive(tag)}</td>
                    <td className="px-4 md:px-6 py-3 text-slate-600 dark:text-slate-400 text-xs">{tag.dataType}</td>
                    <td className="px-4 md:px-6 py-3">
                      <span className={`inline-flex items-center gap-2 font-medium text-xs ${q.textCls}`}>
                        <span className={`w-2 h-2 rounded-full ${q.dotCls}`} />
                        {q.label}
                      </span>
                    </td>
                    <td className="px-4 md:px-6 py-3 text-right whitespace-nowrap">
                      <button
                        type="button"
                        onClick={() => { window.location.hash = `/historian?tags=${encodeURIComponent(tag.id)}`; }}
                        className="text-slate-500 dark:text-slate-400 hover:text-emerald-600 dark:hover:text-emerald-400 transition-colors p-1.5 rounded-md hover:bg-emerald-50 dark:hover:bg-emerald-500/15 mr-1"
                        title="查看历史趋势"
                        aria-label={`查看 ${tag.name} 历史趋势`}
                      >
                        <LineChart className="w-4 h-4" />
                      </button>
                      <button
                        type="button"
                        onClick={() => openAlarms(tag)}
                        className="text-slate-500 dark:text-slate-400 hover:text-amber-600 dark:hover:text-amber-400 transition-colors p-1.5 rounded-md hover:bg-amber-50 dark:hover:bg-amber-500/15 mr-1"
                        title={t('diag.alarmRules')}
                        aria-label={`${tag.name} ${t('diag.alarmRules')}`}
                      >
                        <Bell className="w-4 h-4" />
                      </button>
                      <button
                        type="button"
                        onClick={() => openWrite(tag)}
                        disabled={!canWrite}
                        className="text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 transition-colors p-1.5 rounded-md hover:bg-indigo-50 dark:hover:bg-indigo-500/15 disabled:opacity-35 disabled:cursor-not-allowed"
                        title={!canWrite ? ROLE_MIN_HINT.operator : t('diag.write')}
                        aria-label={`${t('diag.write')} ${tag.name}`}
                      >
                        <Send className="w-4 h-4" />
                      </button>
                    </td>
                  </tr>
                );
              })}
              {filteredTags.length === 0 && (
                <tr>
                  <td colSpan={7} className="px-6 py-8 text-center text-slate-500 dark:text-slate-400 text-sm">
                    {tags.length === 0 ? t('diag.noTagsLoaded') : t('diag.noMatch', { q: searchTerm || qualityFilter })}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>

        <div className="flex items-center justify-between border-t border-slate-100 dark:border-slate-800 px-4 md:px-6 py-3 text-xs text-slate-500 dark:text-slate-400">
          <span className="font-mono tabular-nums">
            {t('dev.pagination.total', { n: filteredTags.length })} · {t('dev.pagination.page', { page: safePage, total: totalPages })}
          </span>
          <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={() => setPage((p) => Math.max(1, p - 1))}
              disabled={safePage <= 1}
              aria-label={t('dev.pagination.previous')}
              className="p-1.5 rounded-md border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ChevronLeft className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
              disabled={safePage >= totalPages}
              aria-label={t('dev.pagination.next')}
              className="p-1.5 rounded-md border border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-40"
            >
              <ChevronRight className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      </div>

      {/* 设备影子 */}
      <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
        <div className="px-4 md:px-6 py-4 border-b border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-800/50 flex flex-wrap justify-between items-center gap-3">
          <div className="flex items-center gap-2.5 flex-wrap">
            <Copy className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
            <h3 className="font-bold text-slate-800 dark:text-slate-100 text-sm">{t('diag.shadow.title')}</h3>
            {shadowPending > 0 && (
              <span className="px-2 py-0.5 rounded-full bg-amber-100 dark:bg-amber-500/20 text-amber-800 dark:text-amber-300 text-[11px] font-bold">
                {t('diag.shadow.pendingBadge', { n: shadowPending })}
              </span>
            )}
          </div>
          <div className="relative w-full sm:w-56">
            <Search className="w-3.5 h-3.5 absolute left-2.5 top-2.5 text-slate-400" />
            <input
              type="text"
              aria-label={t('diag.shadow.search')}
              placeholder={t('diag.shadow.search')}
              value={shadowSearch}
              onChange={(e) => setShadowSearch(e.target.value)}
              className="w-full pl-8 pr-3 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs focus:outline-none focus:border-indigo-500"
            />
          </div>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full min-w-[680px] text-left border-collapse">
            <thead>
              <tr className="bg-slate-50 dark:bg-slate-800/60 text-slate-500 dark:text-slate-400 text-[11px] font-bold tracking-wider">
                <th className="px-4 md:px-6 py-2.5 border-b border-slate-200 dark:border-slate-800">{t('diag.col.tag')}</th>
                <th className="px-4 md:px-6 py-2.5 border-b border-slate-200 dark:border-slate-800">{t('diag.col.channel')}</th>
                <th className="px-4 md:px-6 py-2.5 border-b border-slate-200 dark:border-slate-800">{t('diag.shadow.reported')}</th>
                <th className="px-4 md:px-6 py-2.5 border-b border-slate-200 dark:border-slate-800">{t('diag.shadow.desired')}</th>
                <th className="px-4 md:px-6 py-2.5 border-b border-slate-200 dark:border-slate-800">{t('diag.shadow.state')}</th>
              </tr>
            </thead>
            <tbody className="text-sm text-slate-600 dark:text-slate-300">
              {filteredShadows.map((s) => (
                <tr key={s.tagId} className="border-b border-slate-100 dark:border-slate-800 hover:bg-slate-50 dark:hover:bg-slate-800/50 transition-colors">
                  <td className="px-4 md:px-6 py-2.5 font-mono font-medium text-slate-900 dark:text-slate-100 text-xs">{s.name}</td>
                  <td className="px-4 md:px-6 py-2.5 text-xs text-slate-600 dark:text-slate-300" title={s.channel}>{chLabel(s.channel)}</td>
                  <td className="px-4 md:px-6 py-2.5 font-mono tabular-nums text-xs">
                    {s.reported ? (
                      <span className="inline-flex items-center gap-1.5">
                        <span className={`w-1.5 h-1.5 rounded-full ${s.reported.quality === 'Bad' ? 'bg-rose-500' : s.reported.quality === 'Uncertain' ? 'bg-amber-400' : 'bg-emerald-500'}`} />
                        <span className="text-slate-800 dark:text-slate-100 font-semibold">{formatShadowValue(s.reported.value)}</span>
                        <span className="text-slate-500 dark:text-slate-400 text-[11px]">{new Date(s.reported.ts).toLocaleTimeString()}</span>
                      </span>
                    ) : <span className="text-slate-400">—</span>}
                  </td>
                  <td className="px-4 md:px-6 py-2.5 font-mono tabular-nums text-xs">
                    {s.desired ? (
                      <span title={`${s.desired.by ? `${t('diag.shadow.by')} ${s.desired.by} · ` : ''}${new Date(s.desired.ts).toLocaleTimeString()}`}>
                        <span className="text-indigo-700 dark:text-indigo-400 font-semibold">{formatShadowValue(s.desired.value)}</span>
                        {s.desired.by ? <span className="text-slate-500 dark:text-slate-400 text-[11px] ml-1">@{s.desired.by}</span> : null}
                      </span>
                    ) : <span className="text-slate-400">—</span>}
                  </td>
                  <td className="px-4 md:px-6 py-2.5">
                    <span className={`px-2 py-0.5 rounded-full text-[11px] font-bold ${
                      s.state === 'pending'
                        ? 'bg-amber-100 text-amber-800 dark:bg-amber-500/20 dark:text-amber-300'
                        : 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
                    }`}>
                      {s.state === 'pending' ? t('diag.shadow.pending') : t('diag.shadow.synced')}
                    </span>
                  </td>
                </tr>
              ))}
              {filteredShadows.length === 0 && (
                <tr>
                  <td colSpan={5} className="px-6 py-6 text-center text-slate-500 dark:text-slate-400 text-xs">
                    {shadows.length === 0 ? t('diag.shadow.empty') : t('diag.noMatch', { q: shadowSearch })}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
        <div className="px-4 md:px-6 py-2 bg-slate-50 dark:bg-slate-800/40 text-[11px] text-slate-500 dark:text-slate-400">
          {t('diag.shadow.hint')}
        </div>
      </div>

      {/* 写入弹窗（统一无障碍 Modal） */}
      <Modal
        open={Boolean(writeTarget)}
        onClose={() => setWriteTarget(null)}
        title={t('diag.writeTitle')}
        maxWidthClass="max-w-md"
        footer={
          <>
            <Button variant="secondary" size="sm" onClick={() => setWriteTarget(null)}>
              {t('diag.close')}
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={writeBusy}
              icon={<Send className="w-3.5 h-3.5" />}
              onClick={() => void submitWrite()}
            >
              {t('diag.confirmWrite')}
            </Button>
          </>
        }
      >
        {writeTarget && (
          <div className="space-y-4">
            <div>
              <div className="text-xs font-medium text-slate-500 dark:text-slate-400 mb-1">{t('diag.label.tag')}</div>
              <div className="text-sm font-mono font-medium text-slate-900 dark:text-slate-100">
                {writeTarget.tag.name}
                {writeTarget.tag.unit && <span className="ml-1 text-slate-500 dark:text-slate-400">({writeTarget.tag.unit})</span>}
              </div>
              <div className="text-[11px] text-slate-500 dark:text-slate-400 font-mono mt-0.5">
                {chLabel(writeTarget.tag.channelId)} · {writeTarget.tag.address} · {writeTarget.tag.dataType}
              </div>
            </div>
            <div>
              <div className="text-xs font-medium text-slate-500 dark:text-slate-400 mb-1">{t('diag.label.currentValue')}</div>
              <div className="text-sm text-slate-700 dark:text-slate-200 font-mono tabular-nums">{formatLive(writeTarget.tag)}</div>
            </div>
            <div>
              <label htmlFor="diag-write-val" className="block text-xs font-medium text-slate-600 dark:text-slate-300 mb-1">
                {t('diag.label.newValue')}
              </label>
              {writeTarget.tag.dataType === 'Bool' ? (
                <select
                  id="diag-write-val"
                  value={writeValue}
                  onChange={(e) => setWriteValue(e.target.value)}
                  className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                >
                  <option value="true">TRUE</option>
                  <option value="false">FALSE</option>
                </select>
              ) : (
                <input
                  id="diag-write-val"
                  type="text"
                  value={writeValue}
                  onChange={(e) => setWriteValue(e.target.value)}
                  inputMode={writeTarget.tag.dataType === 'String' ? 'text' : 'decimal'}
                  className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                />
              )}
              <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1.5">{t('diag.writeWarning')}</p>
            </div>
            {writeResult && (
              <div
                className={`px-3 py-2 rounded-md text-xs flex items-center gap-2 ${
                  writeResult.ok
                    ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
                    : 'bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300'
                }`}
              >
                {writeResult.ok ? <Check className="w-3.5 h-3.5" /> : <X className="w-3.5 h-3.5" />}
                {writeResult.msg}
              </div>
            )}
          </div>
        )}
      </Modal>

      {/* 告警规则弹窗（统一无障碍 Modal） */}
      <Modal
        open={Boolean(alarmTarget)}
        onClose={() => setAlarmTarget(null)}
        title={
          <span className="inline-flex items-center gap-2">
            <Bell className="w-4 h-4 text-amber-500" /> {t('diag.alarmRules')}
          </span>
        }
        maxWidthClass="max-w-md"
      >
        {alarmTarget && (
          <div className="space-y-4">
            <div className="text-sm font-mono font-medium text-slate-900 dark:text-slate-100">{alarmTarget.tag.name}</div>

            {tagRules.length > 0 && (
              <div className="space-y-2">
                {tagRules.map((rule) => (
                  <div key={rule.id} className="flex items-center justify-between px-3 py-2 bg-slate-50 dark:bg-slate-800/60 rounded-lg border border-slate-200 dark:border-slate-700">
                    <div className="text-xs">
                      <span className={`font-bold ${alarmKindColorCls(rule.kind)}`}>{t(`diag.kind.${rule.kind}`)}</span>
                      <span className="font-mono ml-1 text-slate-800 dark:text-slate-100">{rule.threshold}</span>
                      <span className="text-slate-500 dark:text-slate-400 ml-2">{t('diag.hysteresis')} {rule.hysteresis}</span>
                    </div>
                    <div className="flex items-center gap-1">
                      <button
                        type="button"
                        disabled={!canEditAlarms}
                        title={!canEditAlarms ? ROLE_MIN_HINT.engineer : undefined}
                        onClick={() => void updateAlarm(rule.id, { enabled: !rule.enabled }).then(loadAlarmRules).catch((e) => toast(String((e as Error).message ?? e), false))}
                        className={`px-2 py-0.5 rounded text-[11px] font-bold disabled:opacity-40 disabled:cursor-not-allowed ${
                          rule.enabled
                            ? 'bg-emerald-100 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-300'
                            : 'bg-slate-200 text-slate-600 dark:bg-slate-700 dark:text-slate-300'
                        }`}
                      >
                        {rule.enabled ? t('diag.enabled') : t('diag.disabled')}
                      </button>
                      <button
                        type="button"
                        disabled={!canEditAlarms}
                        onClick={() => void deleteAlarm(rule.id).then(loadAlarmRules).catch((e) => toast(String((e as Error).message ?? e), false))}
                        className="p-1 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 disabled:opacity-40 disabled:cursor-not-allowed"
                        title={!canEditAlarms ? ROLE_MIN_HINT.engineer : t('diag.delete')}
                        aria-label={t('diag.delete')}
                      >
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </div>
                ))}
              </div>
            )}

            <div className="pt-2 border-t border-slate-100 dark:border-slate-800">
              <div className="text-xs font-semibold text-slate-600 dark:text-slate-300 mb-2">{t('diag.newRule')}</div>
              <div className="flex flex-wrap items-center gap-2">
                <select
                  aria-label={t('alarms.field.kind')}
                  disabled={!canEditAlarms}
                  value={alarmKind}
                  onChange={(e) => setAlarmKind(e.target.value as 'high' | 'low')}
                  className="px-2 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs font-semibold disabled:opacity-60"
                >
                  <option value="high">{t('diag.kind.high')} &gt;</option>
                  <option value="low">{t('diag.kind.low')} &lt;</option>
                </select>
                <input
                  type="text"
                  aria-label={t('diag.threshold')}
                  disabled={!canEditAlarms}
                  placeholder={t('diag.threshold')}
                  value={alarmThreshold}
                  onChange={(e) => setAlarmThreshold(e.target.value)}
                  className="w-24 px-2 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono disabled:opacity-60"
                />
                <span className="text-[11px] text-slate-500 dark:text-slate-400">{t('diag.hysteresis')}</span>
                <input
                  type="text"
                  aria-label={t('diag.hysteresis')}
                  disabled={!canEditAlarms}
                  value={alarmHyst}
                  onChange={(e) => setAlarmHyst(e.target.value)}
                  className="w-16 px-2 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono disabled:opacity-60"
                />
                <button
                  type="button"
                  onClick={() => void submitAlarm()}
                  disabled={alarmBusy || !alarmThreshold || !canEditAlarms}
                  title={!canEditAlarms ? ROLE_MIN_HINT.engineer : t('alarms.save')}
                  aria-label={t('alarms.save')}
                  className="px-3 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-50 disabled:cursor-not-allowed flex items-center"
                >
                  {alarmBusy ? <Loader2 className="w-3 h-3 animate-spin" /> : <Check className="w-3 h-3" />}
                </button>
              </div>
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
