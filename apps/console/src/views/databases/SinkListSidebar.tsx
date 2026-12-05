import React from 'react';
import { Database, HardDrive, Star, Sparkles, AlertTriangle } from 'lucide-react';
import type { DatabaseDriverDescriptor, DatabaseSink } from '../../api';
import { useI18n } from '../../i18n';

interface Props {
  sinks: DatabaseSink[];
  drivers: DatabaseDriverDescriptor[];
  selectedId: string | null;
  onSelect: (id: string) => void;
}

export function driverBadgeClass(driver: string): string {
  switch (driver) {
    case 'tdengine':
      return 'bg-emerald-50 text-emerald-700 border-emerald-200 dark:bg-emerald-950/60 dark:text-emerald-300 dark:border-emerald-800';
    case 'influxdb2':
      return 'bg-sky-50 text-sky-700 border-sky-200 dark:bg-sky-950/60 dark:text-sky-300 dark:border-sky-800';
    case 'iotdb':
      return 'bg-violet-50 text-violet-700 border-violet-200 dark:bg-violet-950/60 dark:text-violet-300 dark:border-violet-800';
    case 'sqlite':
      return 'bg-slate-100 text-slate-700 border-slate-200 dark:bg-slate-800 dark:text-slate-300 dark:border-slate-700';
    default:
      return 'bg-indigo-50 text-indigo-700 border-indigo-200 dark:bg-indigo-950/60 dark:text-indigo-300 dark:border-indigo-800';
  }
}

export function stateDotClass(state: string): string {
  switch (state) {
    case 'online':
      return 'bg-emerald-500';
    case 'offline':
      return 'bg-rose-500';
    case 'degraded':
      return 'bg-amber-500';
    default:
      return 'bg-slate-400';
  }
}

export default function SinkListSidebar({ sinks, drivers, selectedId, onSelect }: Props): React.JSX.Element {
  const { t, lang } = useI18n();
  const plannedDrivers = drivers.filter((d) => !d.available);

  const routingChip = (mode: string): string => {
    if (mode === 'all') return lang === 'zh' ? '全量写入' : 'All tags';
    if (mode === 'channels') return lang === 'zh' ? '按通道' : 'Channels';
    if (mode === 'rules_only') return lang === 'zh' ? '仅规则快照' : 'Rules only';
    return lang === 'zh' ? '只读/停写' : 'Read-only';
  };

  return (
    <div className="space-y-4">
      <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
        <div className="px-4 py-3.5 border-b border-slate-100 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-800/40 flex items-center justify-between">
          <span className="font-bold text-slate-800 dark:text-slate-100 text-sm flex items-center gap-2">
            <Database className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
            {t('db.listTitle', { n: sinks.length })}
          </span>
        </div>
        <div className="divide-y divide-slate-100 dark:divide-slate-800">
          {sinks.map((sink) => {
            const active = sink.id === selectedId;
            const st = sink.status;
            const driverMeta = drivers.find((d) => d.kind === sink.driver);
            return (
              <button
                key={sink.id}
                type="button"
                onClick={() => onSelect(sink.id)}
                className={`w-full text-left p-4 transition-colors border-l-2 ${
                  active
                    ? 'bg-indigo-50/60 dark:bg-indigo-950/35 border-indigo-600 dark:border-indigo-400'
                    : 'border-transparent hover:bg-slate-50 dark:hover:bg-slate-800/50'
                }`}
              >
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <span className={`w-2 h-2 rounded-full shrink-0 ${stateDotClass(st.state)}`} title={t(`db.state.${st.state}`)} />
                      <span className="font-semibold text-sm text-slate-900 dark:text-slate-100 truncate">{sink.name}</span>
                    </div>
                    <div className="text-[11px] font-mono text-slate-400 dark:text-slate-500 truncate mt-1">
                      {st.endpoint || sink.id}
                      {st.database ? ` · ${st.database}` : ''}
                    </div>
                  </div>
                  <span className={`px-2 py-0.5 text-[10px] font-bold rounded-full border shrink-0 ${driverBadgeClass(sink.driver)}`}>
                    {driverMeta?.displayName ?? sink.driver}
                  </span>
                </div>

                <div className="flex items-center flex-wrap gap-1.5 mt-2.5">
                  {sink.routing.isPrimaryReader && (
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-amber-50 dark:bg-amber-950/50 text-amber-700 dark:text-amber-300 border border-amber-200 dark:border-amber-800 text-[10px] font-semibold">
                      <Star className="w-2.5 h-2.5 fill-current" /> {t('db.badge.primary')}
                    </span>
                  )}
                  <span className="px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 text-[10px] font-medium">
                    {routingChip(sink.routing.mode)}
                  </span>
                  {sink.source === 'builtin' && (
                    <span className="px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-slate-500 dark:text-slate-400 text-[10px] font-medium inline-flex items-center gap-1">
                      <HardDrive className="w-2.5 h-2.5" /> {t('db.badge.builtin')}
                    </span>
                  )}
                  {sink.source === 'env' && (
                    <span className="px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 text-[10px] font-medium">
                      {t('db.badge.env')}
                    </span>
                  )}
                  {st.queued > 0 && (
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800 text-[10px] font-mono font-bold">
                      <AlertTriangle className="w-2.5 h-2.5" /> {st.queued.toLocaleString()}
                    </span>
                  )}
                </div>
              </button>
            );
          })}
        </div>
      </div>

      {plannedDrivers.length > 0 && (
        <div className="bg-white dark:bg-slate-900 rounded-xl border border-dashed border-slate-300 dark:border-slate-700 p-4">
          <div className="flex items-center gap-2 text-xs font-bold text-slate-600 dark:text-slate-300 mb-2">
            <Sparkles className="w-3.5 h-3.5 text-indigo-500" />
            {t('db.plannedTitle')}
          </div>
          <div className="space-y-2">
            {plannedDrivers.map((d) => (
              <div key={d.kind} className="flex items-center justify-between text-xs">
                <span className="font-medium text-slate-700 dark:text-slate-300">{d.displayName}</span>
                <span className="px-2 py-0.5 rounded-full text-[10px] font-semibold bg-slate-100 dark:bg-slate-800 text-slate-500 dark:text-slate-400">
                  {d.stageHint || 'Stage 2'}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}
