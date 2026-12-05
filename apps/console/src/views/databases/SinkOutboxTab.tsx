import React, { useCallback, useEffect, useState } from 'react';
import { RefreshCw, Send, Trash2, Loader2, AlertTriangle, Info, CheckCircle2 } from 'lucide-react';
import {
  fetchDatabaseOutbox, flushDatabaseOutbox, purgeDatabaseOutbox,
  type DatabaseOutboxSnapshot, type DatabaseSink,
} from '../../api';
import { toast } from '../../components/Toast';
import { confirmDialog } from '../../components/confirm';
import { useI18n } from '../../i18n';
import { useAuth, ROLE_MIN_HINT } from '../../auth';

interface Props {
  sink: DatabaseSink;
  onChanged: () => Promise<void>;
}

export default function SinkOutboxTab({ sink, onChanged }: Props): React.JSX.Element {
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canOperator = can('operator');
  const canAdmin = can('admin');
  const isBuiltin = sink.source === 'builtin';

  const [outbox, setOutbox] = useState<DatabaseOutboxSnapshot | null>(null);
  const [loading, setLoading] = useState(false);
  const [flushing, setFlushing] = useState(false);
  const [purging, setPurging] = useState(false);

  const load = useCallback(async () => {
    if (isBuiltin) return;
    setLoading(true);
    try {
      const snap = await fetchDatabaseOutbox(sink.id, 50);
      setOutbox(snap);
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setLoading(false);
    }
  }, [sink.id, isBuiltin]);

  useEffect(() => {
    void load();
  }, [load]);

  if (isBuiltin) {
    return (
      <div className="flex items-start gap-3 p-5 rounded-lg bg-slate-50 dark:bg-slate-800/60 border border-slate-200 dark:border-slate-700 text-sm text-slate-600 dark:text-slate-300">
        <Info className="w-5 h-5 text-indigo-500 shrink-0 mt-0.5" />
        <div>{t('db.outbox.builtinNote')}</div>
      </div>
    );
  }

  const queued = outbox?.queued ?? sink.status.queued;
  const maxQ = outbox?.maxQueue || sink.maxQueue || 100000;
  const pct = maxQ > 0 ? Math.min(100, Math.round((queued / maxQ) * 100)) : 0;
  const barColor = pct >= 85 ? 'bg-rose-500' : pct >= 50 ? 'bg-amber-500' : 'bg-emerald-500';

  const handleFlush = async (): Promise<void> => {
    setFlushing(true);
    try {
      const res = await flushDatabaseOutbox(sink.id);
      setOutbox(res.outbox);
      toast(lang === 'zh' ? `补传完成，当前剩余 ${res.outbox.queued} 条` : `Flushed; ${res.outbox.queued} remaining`);
      await onChanged();
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
      await load();
    } finally {
      setFlushing(false);
    }
  };

  const handlePurge = async (): Promise<void> => {
    const ok = await confirmDialog({
      title: lang === 'zh' ? `清空 "${sink.name}" 的全部离线积压？` : `Purge outbox for "${sink.name}"?`,
      message: lang === 'zh'
        ? `当前共有 ${queued} 条待发样本与 ${outbox?.alarmQueued ?? 0} 条待发告警。清空后这些未送达缓存将永久丢弃，不可恢复！`
        : `${queued} queued samples and ${outbox?.alarmQueued ?? 0} alarms will be permanently discarded.`,
      danger: true,
    });
    if (!ok) return;
    setPurging(true);
    try {
      const res = await purgeDatabaseOutbox(sink.id);
      toast(lang === 'zh' ? `已清空 ${res.purged} 条离线积压` : `Purged ${res.purged} queued items`);
      await load();
      await onChanged();
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setPurging(false);
    }
  };

  return (
    <div className="space-y-5">
      {/* 指标行 */}
      <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
        <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400">{lang === 'zh' ? '待发点位' : 'Queued Points'}</div>
          <div className={`text-xl font-bold font-mono mt-1 ${queued > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-slate-800 dark:text-slate-100'}`}>
            {queued.toLocaleString()}
          </div>
        </div>
        <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400">{lang === 'zh' ? '累计已写' : 'Total Written'}</div>
          <div className="text-xl font-bold font-mono mt-1 text-emerald-600 dark:text-emerald-400">
            {(outbox?.written ?? sink.status.written).toLocaleString()}
          </div>
        </div>
        <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400">{lang === 'zh' ? '溢出丢弃' : 'Dropped'}</div>
          <div className={`text-xl font-bold font-mono mt-1 ${(outbox?.dropped ?? 0) > 0 ? 'text-rose-600 dark:text-rose-400' : 'text-slate-800 dark:text-slate-100'}`}>
            {(outbox?.dropped ?? sink.status.dropped).toLocaleString()}
          </div>
        </div>
        <div className="p-3.5 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800/50">
          <div className="text-[11px] font-semibold text-slate-500 dark:text-slate-400">{lang === 'zh' ? '上次写入耗时' : 'Last Flush RTT'}</div>
          <div className="text-xl font-bold font-mono mt-1 text-slate-800 dark:text-slate-100">
            {outbox?.lastFlushAt ? `${outbox.lastFlushLatencyMs ?? 0}ms` : '—'}
          </div>
        </div>
      </div>

      {/* 队列水位进度条 */}
      <div className="space-y-1.5">
        <div className="flex items-center justify-between text-xs">
          <span className="font-medium text-slate-600 dark:text-slate-300">
            {t('db.outbox.watermark', { queued: queued.toLocaleString(), max: maxQ.toLocaleString(), pct })}
          </span>
          {outbox?.lastFlushAt ? (
            <span className="text-[11px] font-mono text-slate-400">
              {lang === 'zh' ? '最近送达：' : 'Last flush: '}
              {new Date(outbox.lastFlushAt).toLocaleTimeString()}
            </span>
          ) : null}
        </div>
        <div className="h-2.5 w-full rounded-full bg-slate-200 dark:bg-slate-800 overflow-hidden">
          <div className={`h-full transition-all duration-300 ${barColor}`} style={{ width: `${Math.max(queued > 0 ? 2 : 0, pct)}%` }} />
        </div>
      </div>

      {/* 最近错误信息 */}
      {(outbox?.lastError || sink.status.error) && (
        <div className="flex items-start gap-2.5 p-3.5 rounded-lg bg-rose-50 dark:bg-rose-950/40 border border-rose-200 dark:border-rose-800 text-xs text-rose-700 dark:text-rose-300">
          <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
          <div className="font-mono break-all">{outbox?.lastError || sink.status.error}</div>
        </div>
      )}

      {/* 操作栏 */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="text-xs font-bold text-slate-500 dark:text-slate-400 uppercase tracking-wider">{t('db.outbox.previewTitle')}</div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            disabled={loading}
            onClick={() => void load()}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
            {t('db.refresh')}
          </button>
          <button
            type="button"
            disabled={flushing || !canOperator}
            title={!canOperator ? ROLE_MIN_HINT.operator : undefined}
            onClick={() => void handleFlush()}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-semibold rounded-md bg-indigo-600 text-white hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {flushing ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Send className="w-3.5 h-3.5" />}
            {t('db.action.flush')}
          </button>
          <button
            type="button"
            disabled={purging || !canAdmin || (queued === 0 && (outbox?.alarmQueued ?? 0) === 0)}
            title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
            onClick={() => void handlePurge()}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-semibold rounded-md border border-rose-200 dark:border-rose-800 bg-white dark:bg-slate-900 text-rose-600 dark:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-950/40 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {purging ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Trash2 className="w-3.5 h-3.5" />}
            {t('db.action.purge')}
          </button>
        </div>
      </div>

      {/* 队首样本预览表 */}
      <div className="border border-slate-200 dark:border-slate-800 rounded-lg overflow-x-auto">
        {!outbox || outbox.preview.length === 0 ? (
          <div className="p-8 text-center text-xs text-slate-400 dark:text-slate-500 flex flex-col items-center gap-2">
            <CheckCircle2 className="w-6 h-6 text-emerald-500" />
            <span>{t('db.outbox.empty')}</span>
          </div>
        ) : (
          <table className="w-full text-left text-xs">
            <thead className="bg-slate-50 dark:bg-slate-800/60 border-b border-slate-200 dark:border-slate-800 text-[11px] uppercase font-bold text-slate-500 dark:text-slate-400">
              <tr>
                <th className="px-3 py-2">#ID</th>
                <th className="px-3 py-2">{lang === 'zh' ? '通道' : 'Channel'}</th>
                <th className="px-3 py-2">{lang === 'zh' ? '位号' : 'Tag'}</th>
                <th className="px-3 py-2">{lang === 'zh' ? '值' : 'Value'}</th>
                <th className="px-3 py-2">{lang === 'zh' ? '质量' : 'Quality'}</th>
                <th className="px-3 py-2">{lang === 'zh' ? '采样时间' : 'Timestamp'}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-100 dark:divide-slate-800 font-mono">
              {outbox.preview.map((item) => (
                <tr key={item.id} className="hover:bg-slate-50 dark:hover:bg-slate-800/40">
                  <td className="px-3 py-2 text-slate-400">{item.id}</td>
                  <td className="px-3 py-2 text-slate-600 dark:text-slate-300">{item.channel}</td>
                  <td className="px-3 py-2 font-semibold text-slate-800 dark:text-slate-100">{item.tagName}</td>
                  <td className="px-3 py-2 text-indigo-600 dark:text-indigo-400">
                    {item.dataType === 'String' ? item.strVal : item.value}
                  </td>
                  <td className="px-3 py-2">{item.quality}</td>
                  <td className="px-3 py-2 text-slate-500 dark:text-slate-400">{new Date(item.ts).toLocaleTimeString()}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}
