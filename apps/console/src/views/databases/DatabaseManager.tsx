import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Database, Plus, RefreshCw, Activity, Inbox, Star, Sliders, Table2, Terminal,
} from 'lucide-react';
import {
  fetchDatabases, fetchDatabaseDrivers, fetchConfig,
  type DatabaseDriverDescriptor, type DatabaseSink, type DatabaseSummary, type GatewayChannel,
} from '../../api';
import { Tabs } from '../../components/ui';
import { toast } from '../../components/Toast';
import { useI18n } from '../../i18n';
import { useAuth, ROLE_MIN_HINT } from '../../auth';
import SinkListSidebar, { driverBadgeClass, stateDotClass } from './SinkListSidebar';
import SinkConnectionTab from './SinkConnectionTab';
import SinkOutboxTab from './SinkOutboxTab';
import SinkSchemaTab from './SinkSchemaTab';
import SinkQueryTab from './SinkQueryTab';
import CreateSinkModal from './CreateSinkModal';

type DetailTab = 'connection' | 'outbox' | 'schema' | 'query';

export default function DatabaseManager(): React.JSX.Element {
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canAdmin = can('admin');

  const [drivers, setDrivers] = useState<DatabaseDriverDescriptor[]>([]);
  const [sinks, setSinks] = useState<DatabaseSink[]>([]);
  const [summary, setSummary] = useState<DatabaseSummary | null>(null);
  const [channels, setChannels] = useState<GatewayChannel[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [activeTab, setActiveTab] = useState<DetailTab>('connection');
  const [loading, setLoading] = useState(false);
  const [createOpen, setCreateOpen] = useState(false);

  const loadAll = useCallback(async (preferId?: string, silent = false) => {
    if (!silent) setLoading(true);
    try {
      const [dbRes, driverList, cfg] = await Promise.all([
        fetchDatabases(),
        fetchDatabaseDrivers(),
        fetchConfig().catch(() => ({ channels: [] as GatewayChannel[], tags: [] })),
      ]);
      setDrivers(driverList);
      setSinks(dbRes.sinks ?? []);
      setSummary(dbRes.summary ?? null);
      setChannels(cfg.channels ?? []);
      setSelectedId((prev) => {
        const want = preferId ?? prev;
        if (want && dbRes.sinks.some((s) => s.id === want)) return want;
        return dbRes.sinks[0]?.id ?? null;
      });
    } catch (e) {
      if (!silent) toast(String((e as Error).message ?? e), false);
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadAll();
    const timer = setInterval(() => {
      void fetchDatabases()
        .then((res) => {
          setSinks(res.sinks ?? []);
          setSummary(res.summary ?? null);
        })
        .catch(() => undefined);
    }, 5000);
    return () => clearInterval(timer);
  }, [loadAll]);

  const selectedSink = useMemo(
    () => sinks.find((s) => s.id === selectedId) ?? sinks[0] ?? null,
    [sinks, selectedId],
  );
  const selectedDriver = useMemo(
    () => (selectedSink ? drivers.find((d) => d.kind === selectedSink.driver) : undefined),
    [drivers, selectedSink],
  );

  const totalRatePerMin = useMemo(
    () => sinks.reduce((acc, s) => acc + (s.status?.writeRatePerMin ?? 0), 0),
    [sinks],
  );
  const primarySink = useMemo(
    () => sinks.find((s) => s.id === summary?.primaryReaderId) ?? sinks.find((s) => s.routing.isPrimaryReader) ?? null,
    [sinks, summary],
  );

  return (
    <div className="space-y-6">
      {/* 顶部标题与操作 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-lg font-bold text-slate-800 dark:text-slate-100">{t('db.title')}</h2>
          <p className="text-sm text-slate-500 dark:text-slate-400 mt-1">{t('db.subtitle')}</p>
        </div>
        <div className="flex items-center gap-2.5">
          <button
            type="button"
            disabled={loading}
            onClick={() => void loadAll()}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 text-sm font-medium rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700"
          >
            <RefreshCw className={`w-4 h-4 ${loading ? 'animate-spin' : ''}`} />
            {t('db.refresh')}
          </button>
          <button
            type="button"
            disabled={!canAdmin}
            title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
            onClick={() => setCreateOpen(true)}
            className="inline-flex items-center gap-1.5 px-4 py-2 text-sm font-medium rounded-md bg-indigo-600 text-white hover:bg-indigo-700 shadow-sm disabled:opacity-40 disabled:cursor-not-allowed"
          >
            <Plus className="w-4 h-4" />
            {t('db.addSink')}
          </button>
        </div>
      </div>

      {/* 顶部 4 KPI 卡片 */}
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-4">
        <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 p-5 shadow-sm">
          <div className="flex items-center justify-between text-xs font-semibold text-slate-500 dark:text-slate-400">
            <span>{t('db.kpi.online')}</span>
            <Database className="w-4 h-4 text-emerald-500" />
          </div>
          <div className="text-2xl font-bold font-mono text-slate-900 dark:text-slate-100 mt-2">
            {summary?.online ?? 0} <span className="text-base font-normal text-slate-400">/ {summary?.total ?? 0}</span>
          </div>
          <div className="text-[11px] text-slate-400 dark:text-slate-500 mt-1">
            {t('db.kpi.onlineSub', { external: summary?.external ?? 0 })}
          </div>
        </div>

        <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 p-5 shadow-sm">
          <div className="flex items-center justify-between text-xs font-semibold text-slate-500 dark:text-slate-400">
            <span>{t('db.kpi.written')}</span>
            <Activity className="w-4 h-4 text-indigo-500" />
          </div>
          <div className="text-2xl font-bold font-mono text-slate-900 dark:text-slate-100 mt-2">
            {(summary?.totalWritten ?? 0).toLocaleString()}
          </div>
          <div className="text-[11px] text-slate-400 dark:text-slate-500 mt-1">
            {t('db.kpi.writtenSub', { rate: totalRatePerMin.toLocaleString() })}
          </div>
        </div>

        <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 p-5 shadow-sm">
          <div className="flex items-center justify-between text-xs font-semibold text-slate-500 dark:text-slate-400">
            <span>{t('db.kpi.queued')}</span>
            <Inbox className={`w-4 h-4 ${(summary?.totalQueued ?? 0) > 0 ? 'text-amber-500' : 'text-slate-400'}`} />
          </div>
          <div className={`text-2xl font-bold font-mono mt-2 ${(summary?.totalQueued ?? 0) > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-slate-900 dark:text-slate-100'}`}>
            {(summary?.totalQueued ?? 0).toLocaleString()}
          </div>
          <div className="text-[11px] text-slate-400 dark:text-slate-500 mt-1">
            {t('db.kpi.queuedSub', { dropped: (summary?.totalDropped ?? 0).toLocaleString() })}
          </div>
        </div>

        <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 p-5 shadow-sm">
          <div className="flex items-center justify-between text-xs font-semibold text-slate-500 dark:text-slate-400">
            <span>{t('db.kpi.primary')}</span>
            <Star className="w-4 h-4 text-amber-500" />
          </div>
          <div className="text-lg font-bold text-slate-900 dark:text-slate-100 mt-2 truncate" title={primarySink?.name}>
            {primarySink ? primarySink.name : '—'}
          </div>
          <div className="text-[11px] text-slate-400 dark:text-slate-500 mt-1.5">
            {t('db.kpi.primarySub')}
          </div>
        </div>
      </div>

      {/* 主从双栏内容区 */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6 items-start">
        <div className="lg:col-span-4">
          <SinkListSidebar
            sinks={sinks}
            drivers={drivers}
            selectedId={selectedSink?.id ?? null}
            onSelect={(id) => {
              setSelectedId(id);
              setActiveTab('connection');
            }}
          />
        </div>

        <div className="lg:col-span-8 bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
          {!selectedSink ? (
            <div className="p-12 text-center text-sm text-slate-400">
              {lang === 'zh' ? '请选择左侧数据源，或点击右上角「新增数据源」。' : 'Select a data source on the left or click "Add Data Source".'}
            </div>
          ) : (
            <>
              {/* 选中数据源头部 */}
              <div className="px-6 py-4 border-b border-slate-100 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-800/40 flex flex-wrap items-center justify-between gap-3">
                <div className="flex items-center gap-3 min-w-0">
                  <span className={`w-2.5 h-2.5 rounded-full shrink-0 ${stateDotClass(selectedSink.status.state)}`} />
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <h3 className="font-bold text-base text-slate-900 dark:text-slate-100 truncate">{selectedSink.name}</h3>
                      <span className={`px-2 py-0.5 text-[10px] font-bold rounded-full border ${driverBadgeClass(selectedSink.driver)}`}>
                        {selectedDriver?.displayName ?? selectedSink.driver}
                      </span>
                    </div>
                    <div className="text-xs font-mono text-slate-400 dark:text-slate-500 truncate mt-0.5">
                      ID: {selectedSink.id}
                      {selectedSink.status.endpoint ? ` · ${selectedSink.status.endpoint}` : ''}
                    </div>
                  </div>
                </div>
                <span className="text-xs font-semibold px-2.5 py-1 rounded-full bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300">
                  {t(`db.state.${selectedSink.status.state}`)}
                </span>
              </div>

              {/* 页内 Tabs */}
              <div className="px-6">
                <Tabs<DetailTab>
                  activeId={activeTab}
                  onChange={setActiveTab}
                  items={[
                    { id: 'connection', label: t('db.tab.connection'), icon: <Sliders className="w-4 h-4" /> },
                    {
                      id: 'outbox',
                      label: t('db.tab.outbox'),
                      icon: <Inbox className="w-4 h-4" />,
                      badge: selectedSink.status.queued > 0 ? (
                        <span className="px-1.5 py-0.5 rounded-full text-[10px] font-mono font-bold bg-amber-100 dark:bg-amber-950 text-amber-700 dark:text-amber-300">
                          {selectedSink.status.queued}
                        </span>
                      ) : undefined,
                    },
                    { id: 'schema', label: t('db.tab.schema'), icon: <Table2 className="w-4 h-4" /> },
                    ...(selectedSink.status.capabilities.queryExplorer
                      ? [{ id: 'query' as const, label: t('db.tab.query'), icon: <Terminal className="w-4 h-4" /> }]
                      : []),
                  ]}
                />
              </div>

              <div className="p-6">
                {activeTab === 'connection' && (
                  <SinkConnectionTab
                    sink={selectedSink}
                    driver={selectedDriver}
                    channels={channels}
                    onSaved={(pref) => loadAll(pref, true)}
                    onDeleted={() => loadAll(undefined, false)}
                  />
                )}
                {activeTab === 'outbox' && (
                  <SinkOutboxTab
                    sink={selectedSink}
                    onChanged={() => loadAll(selectedSink.id, true)}
                  />
                )}
                {activeTab === 'schema' && <SinkSchemaTab sink={selectedSink} />}
                {activeTab === 'query' && <SinkQueryTab sink={selectedSink} driver={selectedDriver} />}
              </div>
            </>
          )}
        </div>
      </div>

      <CreateSinkModal
        open={createOpen}
        drivers={drivers}
        channels={channels}
        onClose={() => setCreateOpen(false)}
        onCreated={async (id) => {
          await loadAll(id, false);
          setActiveTab('connection');
        }}
      />
    </div>
  );
}
