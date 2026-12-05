import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Plus, Save, Download, Upload, Trash2, AlertTriangle, Radio, ArrowLeft, BookMarked } from 'lucide-react';
import { PROTOCOL_CONFIGS, getParamSchema, validateAddress, validateChannelParams, type Protocol } from '../shared';
import {
  applyTemplate, clearChannelFrames, createChannel, createTag, deleteChannel, deleteTag, deleteTagsBatch, exportChannelConfig,
  fetchChannelFrames, fetchChannelHTTPCursor, fetchChannelRDBCursor, fetchConfig, fetchTemplates, importChannelConfig,
  resetChannelHTTPCursor, resetChannelRDBCursor, testChannelConnection, updateChannel, updateTag,
  type CapturedFrame, type ChannelTestResult, type ConsoleRole, type DeviceTemplate, type GatewayChannel, type GatewayTag,
} from '../api';
import { useRuntime } from '../store/runtime';
import { toast } from '../components/Toast';
import { confirmDialog } from '../components/confirm';
import { Modal, Button, Tabs } from '../components/ui';
import { buildTagsCsv, downloadBlobCsv, TAG_DATA_TYPES } from '../utils/csv';
import { useI18n } from '../i18n';
import { useAuth, ROLE_MIN_HINT } from '../auth';
import ChannelList from './devices/ChannelList';
import ChannelConnectionTab from './devices/ChannelConnectionTab';
import ChannelTagsTab from './devices/ChannelTagsTab';
import ChannelFramesTab from './devices/ChannelFramesTab';
import CsvImportWizard from './devices/CsvImportWizard';
import RdbTableImporterModal from './devices/RdbTableImporterModal';
import HttpResponseImporterModal from './devices/HttpResponseImporterModal';
import OpcuaNodeBrowserModal from './devices/OpcuaNodeBrowserModal';
import BatchEditTagsModal from './devices/BatchEditTagsModal';
import DeviceTemplateLibrary from './devices/DeviceTemplateLibrary';
import ApplyTemplateModal from './devices/ApplyTemplateModal';
import SaveTemplateModal from './devices/SaveTemplateModal';

type DeviceManagementProps = {
  userRole?: ConsoleRole;
  standalone?: boolean;
  routeId?: string;
  routeMode?: 'view' | 'edit';
  onBack?: () => void;
};

export default function DeviceManagement({
  userRole: _userRole = 'operator',
  standalone = false,
  routeId,
  routeMode = 'edit',
  onBack,
}: DeviceManagementProps) {
  const channelStatus = useRuntime((s) => s.channels);
  const liveValues = useRuntime((s) => s.liveValues);
  const connect = useRuntime((s) => s.connect);
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canEngineer = can('engineer');
  const canAdmin = can('admin');
  const canOperator = can('operator');

  const [channels, setChannels] = useState<GatewayChannel[]>([]);
  const [tags, setTags] = useState<GatewayTag[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(routeId ?? null);
  const [draft, setDraft] = useState<GatewayChannel | null>(null);
  const [portText, setPortText] = useState('502');
  const [pollText, setPollText] = useState('1000');
  const [protocolFilter, setProtocolFilter] = useState<string>('All');
  const [channelSearch, setChannelSearch] = useState('');
  const [channelPage, setChannelPage] = useState(1);
  const [activeTab, setActiveTab] = useState<'connection' | 'tags' | 'diagnostics'>('connection');
  const [frames, setFrames] = useState<CapturedFrame[]>([]);
  const [framesPaused, setFramesPaused] = useState(false);
  const [busy, setBusy] = useState(false);
  const [isAddOpen, setIsAddOpen] = useState(false);
  const [isCsvWizardOpen, setIsCsvWizardOpen] = useState(false);
  const [isRdbImporterOpen, setIsRdbImporterOpen] = useState(false);
  const [isHttpImporterOpen, setIsHttpImporterOpen] = useState(false);
  const [isOpcuaBrowserOpen, setIsOpcuaBrowserOpen] = useState(false);
  const [listView, setListView] = useState<'channels' | 'templates'>('channels');
  const [templates, setTemplates] = useState<DeviceTemplate[]>([]);
  const [batchEditIds, setBatchEditIds] = useState<string[] | null>(null);
  const [applyTplModal, setApplyTplModal] = useState<{ mode: 'create_channel' | 'append_tags'; template?: DeviceTemplate | null } | null>(null);
  const [saveTplModal, setSaveTplModal] = useState<{ mode: 'from_channel' | 'create' | 'edit'; initial?: DeviceTemplate | null } | null>(null);
  const [quickTemplateId, setQuickTemplateId] = useState('');
  const [resetCursorBusy, setResetCursorBusy] = useState(false);
  const [rdbCursor, setRdbCursor] = useState<{ cursor: string; hasCursor: boolean } | null>(null);
  const [newChannel, setNewChannel] = useState({ name: '', protocol: 'Modbus TCP' as Protocol, host: '192.168.1.100', portText: '502' });
  const [tagModal, setTagModal] = useState<{
    mode: 'add' | 'edit';
    draft: GatewayTag;
    scaleText: string;
    offsetText: string;
    engMinText: string;
    engMaxText: string;
  } | null>(null);
  const [tagAddrError, setTagAddrError] = useState<string | null>(null);
  const [testBusy, setTestBusy] = useState(false);
  const [testResult, setTestResult] = useState<ChannelTestResult | null>(null);
  const importFileRef = useRef<HTMLInputElement>(null);

  const loadConfig = async (): Promise<void> => {
    const config = await fetchConfig();
    const list = Array.isArray(config.channels) ? config.channels : [];
    setChannels(list);
    setTags(Array.isArray(config.tags) ? config.tags : []);
    setSelectedId((prev) => {
      if (routeId && list.some((c) => c.id === routeId)) return routeId;
      return prev && list.some((c) => c.id === prev) ? prev : list[0]?.id ?? null;
    });
  };

  const loadTemplates = async (): Promise<void> => {
    try {
      const list = await fetchTemplates();
      setTemplates(list);
    } catch {
      // ignore template load failure when offline
    }
  };

  useEffect(() => {
    connect();
    void loadConfig();
    void loadTemplates();
  }, [connect]);

  useEffect(() => {
    if (routeId) setSelectedId(routeId);
  }, [routeId]);

  useEffect(() => {
    setChannelPage(1);
  }, [channelSearch, protocolFilter]);

  const selected = channels.find((c) => c.id === selectedId) ?? null;
  const selectedTags = useMemo(() => tags.filter((tag) => tag.channelId === selectedId), [tags, selectedId]);
  const existingTagNames = useMemo(() => new Set(selectedTags.map((tag) => tag.name)), [selectedTags]);
  const meta = draft ? PROTOCOL_CONFIGS[draft.protocol as Protocol] : null;
  const readOnly = standalone && routeMode === 'view';

  useEffect(() => {
    setDraft(selected ? { ...selected, params: { ...selected.params } } : null);
    setPortText(selected ? String(selected.port) : '502');
    setPollText(selected ? String(selected.pollIntervalMs) : '1000');
    setActiveTab('connection');
    setTestResult(null);
    setRdbCursor(null);
  }, [selectedId, selected?.name, selected?.host, selected?.port]);

  useEffect(() => {
    if (!selected || (selected.protocol !== 'SQL / RDB' && selected.protocol !== 'HTTP / REST API')) {
      setRdbCursor(null);
      return;
    }
    let cancelled = false;
    const loader = selected.protocol === 'HTTP / REST API' ? fetchChannelHTTPCursor : fetchChannelRDBCursor;
    loader(selected.id)
      .then((res) => {
        if (!cancelled) setRdbCursor({ cursor: res.cursor, hasCursor: res.hasCursor });
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [selected?.id, selected?.protocol, activeTab]);

  // 报文诊断轮询
  useEffect(() => {
    if (activeTab !== 'diagnostics' || !selectedId) return;
    const load = (): void => {
      fetchChannelFrames(selectedId).then((d) => setFrames(d.frames)).catch(() => {});
    };
    load();
    if (framesPaused) return;
    const timer = setInterval(load, 2000);
    return () => clearInterval(timer);
  }, [activeTab, selectedId, framesPaused]);

  const statusOf = (id: string): string => channelStatus[id]?.state ?? '—';

  const isChannelDirty = useMemo(() => {
    if (!draft || !selected) return false;
    return (
      draft.name !== selected.name ||
      draft.host !== selected.host ||
      portText !== String(selected.port) ||
      pollText !== String(selected.pollIntervalMs) ||
      draft.enabled !== selected.enabled ||
      JSON.stringify(draft.params) !== JSON.stringify(selected.params)
    );
  }, [draft, selected, portText, pollText]);

  const openDeviceRoute = (id: string, mode: 'view' | 'edit'): void => {
    window.location.hash = `/devices/${encodeURIComponent(id)}?mode=${mode}`;
  };

  const openTagModal = (mode: 'add' | 'edit', tag: GatewayTag): void => {
    setTagAddrError(null);
    setTagModal({
      mode,
      draft: tag,
      scaleText: String(tag.scale),
      offsetText: String(tag.offset),
      engMinText: tag.engMin !== undefined ? String(tag.engMin) : '',
      engMaxText: tag.engMax !== undefined ? String(tag.engMax) : '',
    });
  };

  const saveChannel = async (): Promise<boolean> => {
    if (!draft || readOnly || !canEngineer) return false;
    const isSqliteRdb = draft.protocol === 'SQL / RDB' && draft.params.dbEngine === 'sqlite';
    const isHttpAutoPort = draft.protocol === 'HTTP / REST API' && (!portText.trim() || Number(portText) <= 0);
    const port = isSqliteRdb && (!portText.trim() || Number(portText) <= 0)
      ? 1
      : isHttpAutoPort
        ? (draft.params.scheme === 'https' ? 443 : 80)
        : Number(portText);
    const pollIntervalMs = Number(pollText);
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      toast('端口须为 1~65535 的整数', false);
      return false;
    }
    if (!Number.isFinite(pollIntervalMs) || pollIntervalMs < 100) {
      toast('采集周期须为 ≥ 100ms 的有效数字', false);
      return false;
    }
    const paramCheck = validateChannelParams(draft.protocol as Protocol, draft.params, lang);
    if (!paramCheck.ok) {
      toast(paramCheck.errors.join('；'), false);
      return false;
    }
    setBusy(true);
    try {
      await updateChannel(draft.id, {
        name: draft.name,
        host: draft.host,
        port,
        enabled: draft.enabled,
        pollIntervalMs: Math.round(pollIntervalMs),
        params: draft.params,
      });
      await loadConfig();
      toast(t('dev.toast.channelSaved', { name: draft.name }));
      return true;
    } catch (e) {
      toast(t('dev.toast.saveFailed', { err: e instanceof Error ? e.message : String(e) }), false);
      return false;
    } finally {
      setBusy(false);
    }
  };

  const removeChannel = async (channel: GatewayChannel | null = selected): Promise<void> => {
    if (!channel || readOnly || !canAdmin) return;
    const channelTagCount = tags.filter((tag) => tag.channelId === channel.id).length;
    if (!(await confirmDialog({ title: t('dev.confirm.deleteChannel', { name: channel.name, n: channelTagCount }), danger: true }))) return;
    setBusy(true);
    try {
      await deleteChannel(channel.id);
      await loadConfig();
      toast(t('dev.toast.channelDeleted', { name: channel.name }));
      if (standalone && onBack) onBack();
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setBusy(false);
    }
  };

  const doExportChannel = async (): Promise<void> => {
    if (!selected || !canEngineer) return;
    try {
      await exportChannelConfig(selected.id, selected.name);
    } catch {
      toast(t('dev.exportFailed'), false);
    }
  };

  const doImportChannel = async (file: File): Promise<void> => {
    try {
      const bundle = JSON.parse(await file.text()) as { channel?: { name?: string } };
      if (!bundle.channel?.name) throw new Error(t('dev.importBadFormat'));
      const r = await importChannelConfig(bundle);
      toast(t('dev.importDone', { name: r.channel.name, n: r.importedTags }));
      await loadConfig();
      setSelectedId(r.channel.id);
    } catch (e) {
      toast(e instanceof Error ? e.message : t('dev.importFailed'), false);
    }
  };

  const addChannel = async (): Promise<void> => {
    if (!newChannel.name.trim() || !canEngineer) return;
    const port = Number(newChannel.portText);
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      toast('端口须为 1~65535 的整数', false);
      return;
    }
    setBusy(true);
    try {
      if (quickTemplateId) {
        const res = await applyTemplate(quickTemplateId, {
          mode: 'create_channel',
          channelName: newChannel.name.trim(),
          host: newChannel.host.trim(),
          port,
          enabled: true,
        });
        setIsAddOpen(false);
        setQuickTemplateId('');
        await loadConfig();
        if (res.channel?.id) setSelectedId(res.channel.id);
        toast(t('dev.tpl.applyCreateDone', { name: newChannel.name.trim(), n: res.createdCount }));
        return;
      }
      const params: Record<string, string | number | boolean> = {};
      for (const f of getParamSchema(newChannel.protocol)) params[f.key] = f.default;
      if (newChannel.protocol === 'OPC UA' && newChannel.host.trim()) {
        params.endpointUrl = `opc.tcp://${newChannel.host.trim()}:${port}`;
      }
      const created = await createChannel({
        name: newChannel.name.trim(),
        protocol: newChannel.protocol,
        host: newChannel.host,
        port,
        enabled: true,
        pollIntervalMs: newChannel.protocol === 'SQL / RDB' ? 2000 : 1000,
        params,
      });
      setIsAddOpen(false);
      await loadConfig();
      setSelectedId(created.id);
      toast(t('dev.toast.channelCreated', { name: created.name }));
    } catch (e) {
      toast(t('dev.toast.createFailed', { err: e instanceof Error ? e.message : String(e) }), false);
    } finally {
      setBusy(false);
    }
  };

  const runConnectionTest = async (): Promise<void> => {
    if (!draft || !canEngineer) return;
    if (isChannelDirty && !readOnly) {
      const saveFirst = await confirmDialog({
        title: '通道配置存在未保存修改',
        message: '连接测试将使用网关已保存的连接参数。是否先保存修改再执行测试？',
        confirmText: '保存并测试',
      });
      if (!saveFirst) return;
      const ok = await saveChannel();
      if (!ok) return;
    }
    setTestBusy(true);
    setTestResult(null);
    try {
      const result = await testChannelConnection(draft.id);
      setTestResult(result);
      toast(result.ok ? t('dev.toast.connTestOk') : t('dev.toast.connTestFail'), result.ok);
    } catch (e) {
      toast(t('dev.toast.testFailed', { err: e instanceof Error ? e.message : String(e) }), false);
    } finally {
      setTestBusy(false);
    }
  };

  const handleResetRdbCursor = async (): Promise<void> => {
    if (!draft || readOnly || !canAdmin) return;
    if (
      !(await confirmDialog({
        title: t('dev.rdb.resetCursor'),
        message: t('dev.rdb.resetCursorConfirm'),
        danger: true,
      }))
    ) {
      return;
    }
    setResetCursorBusy(true);
    try {
      const resetFn = draft.protocol === 'HTTP / REST API' ? resetChannelHTTPCursor : resetChannelRDBCursor;
      await resetFn(draft.id);
      setRdbCursor({ cursor: '', hasCursor: false });
      toast(t('dev.rdb.resetCursorOk'));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setResetCursorBusy(false);
    }
  };

  const handleCalibrateRdbCursor = async (targetCursor: string): Promise<void> => {
    if (!draft || readOnly || !canAdmin) return;
    setResetCursorBusy(true);
    try {
      const resetFn = draft.protocol === 'HTTP / REST API' ? resetChannelHTTPCursor : resetChannelRDBCursor;
      const res = await resetFn(draft.id, targetCursor);
      setRdbCursor({ cursor: res.cursor, hasCursor: Boolean(res.cursor) });
      toast(t('dev.rdb.calibrateCursorOk', { cursor: res.cursor }));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setResetCursorBusy(false);
    }
  };

  const openTagAdd = (): void => {
    if (!selected || !canEngineer) return;
    openTagModal('add', {
      id: '',
      channelId: selected.id,
      name: `${selected.name}.`,
      address: PROTOCOL_CONFIGS[selected.protocol as Protocol].sampleAddress,
      dataType: 'Float',
      unit: '',
      scale: 1,
      offset: 0,
      description: '',
    });
  };

  const submitTag = async (): Promise<void> => {
    if (!tagModal || readOnly || !canEngineer) return;
    const validation = validateAddress((selected?.protocol ?? 'Modbus TCP') as Protocol, tagModal.draft.address, lang);
    if (!validation.ok) {
      setTagAddrError(validation.error ?? t('dev.addrInvalid'));
      return;
    }
    const scale = Number(tagModal.scaleText);
    const offset = Number(tagModal.offsetText);
    if (!Number.isFinite(scale) || !Number.isFinite(offset)) {
      toast('比例系数与偏移量须为有效数字', false);
      return;
    }
    let engMin: number | undefined;
    let engMax: number | undefined;
    if (tagModal.engMinText.trim() !== '') {
      engMin = Number(tagModal.engMinText);
      if (!Number.isFinite(engMin)) {
        toast('量程下限须为有效数字', false);
        return;
      }
    }
    if (tagModal.engMaxText.trim() !== '') {
      engMax = Number(tagModal.engMaxText);
      if (!Number.isFinite(engMax)) {
        toast('量程上限须为有效数字', false);
        return;
      }
    }
    if (engMin !== undefined && engMax !== undefined && engMin >= engMax) {
      toast('量程下限必须小于量程上限', false);
      return;
    }
    const payload: GatewayTag = { ...tagModal.draft, scale, offset, engMin, engMax };
    setTagAddrError(null);
    setBusy(true);
    try {
      if (tagModal.mode === 'add') await createTag(payload);
      else await updateTag(payload.id, payload);
      setTagModal(null);
      await loadConfig();
      toast(t('dev.toast.tagSaved'));
    } catch (e) {
      toast(t('dev.toast.saveFailed', { err: e instanceof Error ? e.message : String(e) }), false);
    } finally {
      setBusy(false);
    }
  };

  const removeTag = async (id: string, name: string): Promise<void> => {
    if (readOnly || !canEngineer) return;
    if (!(await confirmDialog({ title: t('dev.confirm.deleteTag', { name }), danger: true }))) return;
    try {
      await deleteTag(id);
      await loadConfig();
      toast(t('dev.toast.tagDeleted', { name }));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    }
  };

  const exportTagsCsv = (): void => {
    const csv = buildTagsCsv(selectedTags);
    downloadBlobCsv(`${selected?.name ?? 'tags'}_tags_${Date.now()}.csv`, csv);
    toast(t('dev.toast.exported', { n: selectedTags.length }));
  };

  const handleBatchDeleteTags = async (tagIds: string[]): Promise<void> => {
    if (!canEngineer || tagIds.length === 0) return;
    const ok = await confirmDialog({
      title: t('dev.tags.batchDeleteConfirmTitle', { n: tagIds.length }),
      message: t('dev.tags.batchDeleteConfirmMsg', { n: tagIds.length }),
      danger: true,
    });
    if (!ok) return;
    try {
      const res = await deleteTagsBatch(tagIds);
      await loadConfig();
      toast(t('dev.tags.batchDeleted', { n: res.deletedCount }));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    }
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap justify-between items-start sm:items-center gap-3">
        <div>
          <h2 className="text-lg font-bold text-slate-800 dark:text-slate-100">{t('dev.title')}</h2>
          <p className="text-sm text-slate-500 dark:text-slate-400 mt-1">{t('dev.subtitle')}</p>
        </div>
        {!standalone && (
          <div className="flex items-center gap-2 flex-wrap">
            <input
              ref={importFileRef}
              type="file"
              accept=".json,application/json"
              className="hidden"
              onChange={(e) => {
                const f = e.target.files?.[0];
                if (f) void doImportChannel(f);
                e.target.value = '';
              }}
            />
            <Button
              variant="secondary"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              icon={<Upload className="w-4 h-4" />}
              onClick={() => importFileRef.current?.click()}
            >
              {t('dev.importChannel')}
            </Button>
            <Button
              variant="primary"
              disabled={!canEngineer}
              title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
              icon={<Plus className="w-4 h-4" />}
              onClick={() => setIsAddOpen(true)}
            >
              {t('dev.addChannel')}
            </Button>
          </div>
        )}
      </div>

      {!standalone ? (
        <div className="space-y-4">
          <Tabs<'channels' | 'templates'>
            activeId={listView}
            onChange={setListView}
            items={[
              { id: 'channels', label: `${t('dev.view.channels')} (${channels.length})` },
              { id: 'templates', label: `${t('dev.view.templates')} (${templates.length})` },
            ]}
          />
          {listView === 'channels' ? (
            <ChannelList
              channels={channels}
              tags={tags}
              selectedId={selectedId}
              statusOf={statusOf}
              channelSearch={channelSearch}
              onSearchChange={setChannelSearch}
              protocolFilter={protocolFilter}
              onProtocolFilterChange={setProtocolFilter}
              channelPage={channelPage}
              onPageChange={setChannelPage}
              canEngineer={canEngineer}
              canAdmin={canAdmin}
              onOpenRoute={openDeviceRoute}
              onRemoveChannel={(ch) => void removeChannel(ch)}
            />
          ) : (
            <DeviceTemplateLibrary
              templates={templates}
              canEngineer={canEngineer}
              onRefresh={loadTemplates}
              onCreateChannelFromTemplate={(tpl) => setApplyTplModal({ mode: 'create_channel', template: tpl })}
              onOpenEditor={(mode, initial) => setSaveTplModal({ mode, initial: initial ?? null })}
            />
          )}
        </div>
      ) : (
        <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm overflow-hidden">
          {!draft || !selected ? (
            <div className="p-12 text-center text-slate-500 dark:text-slate-400 text-sm">{t('dev.selectChannelHint')}</div>
          ) : (
            <>
              {/* 头部 */}
              <div className="px-4 md:px-6 py-4 border-b border-slate-200 dark:border-slate-800 flex flex-wrap items-center justify-between gap-3 bg-slate-50 dark:bg-slate-800/50">
                <div className="flex items-center gap-3 min-w-0">
                  {onBack && (
                    <button
                      type="button"
                      onClick={onBack}
                      className="p-2 text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-100 hover:bg-slate-100 dark:hover:bg-slate-800 rounded-md"
                      title={t('dev.tip.back')}
                      aria-label={t('dev.tip.back')}
                    >
                      <ArrowLeft className="w-4 h-4" />
                    </button>
                  )}
                  <div className="min-w-0">
                    <input
                      aria-label={t('dev.col.channelName')}
                      value={draft.name}
                      onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                      readOnly={readOnly}
                      className="font-bold text-slate-900 dark:text-slate-100 bg-transparent border-b border-transparent hover:border-slate-300 dark:hover:border-slate-600 focus:border-indigo-500 focus:outline-none text-base w-52 max-w-full"
                    />
                    <div className="text-[11px] font-mono text-slate-500 dark:text-slate-400 mt-0.5">{meta?.standard}</div>
                  </div>
                  <span className={`px-2 py-0.5 rounded text-[11px] font-bold border shrink-0 ${meta?.color ?? ''}`}>{draft.protocol}</span>
                </div>
                {!readOnly && (
                  <div className="flex items-center gap-2 flex-wrap">
                    <button
                      type="button"
                      onClick={() => setDraft({ ...draft, enabled: !draft.enabled })}
                      className={`px-2.5 py-1 rounded-md text-xs font-bold border transition-colors ${
                        draft.enabled
                          ? 'bg-emerald-50 text-emerald-700 border-emerald-300 dark:bg-emerald-500/15 dark:text-emerald-300 dark:border-emerald-500/40'
                          : 'bg-slate-100 text-slate-600 border-slate-200 dark:bg-slate-800 dark:text-slate-400 dark:border-slate-700'
                      }`}
                    >
                      {draft.enabled ? t('dev.state.enabled') : t('dev.state.disabled')}
                    </button>
                    <button
                      type="button"
                      onClick={() => setSaveTplModal({ mode: 'from_channel' })}
                      disabled={!canEngineer || selectedTags.length === 0}
                      className="inline-flex items-center gap-1 px-2.5 py-1.5 text-xs font-bold text-violet-700 dark:text-violet-300 bg-violet-50 dark:bg-violet-500/15 border border-violet-300 dark:border-violet-500/40 rounded-md hover:bg-violet-100 dark:hover:bg-violet-500/25 disabled:opacity-35 disabled:cursor-not-allowed whitespace-nowrap"
                      title={!canEngineer ? ROLE_MIN_HINT.engineer : t('dev.tpl.saveFromChannel')}
                    >
                      <BookMarked className="w-3.5 h-3.5" /> {t('dev.tpl.saveFromChannel')}
                    </button>
                    <button
                      type="button"
                      onClick={() => void doExportChannel()}
                      className="p-2 text-slate-500 dark:text-slate-400 hover:text-indigo-600 dark:hover:text-indigo-400 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 rounded-md transition-colors"
                      title={t('dev.tip.exportChannel')}
                      aria-label={t('dev.tip.exportChannel')}
                    >
                      <Download className="w-4 h-4" />
                    </button>
                    <button
                      type="button"
                      onClick={() => void removeChannel()}
                      disabled={!canAdmin}
                      className="p-2 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-500/15 rounded-md transition-colors disabled:opacity-35 disabled:cursor-not-allowed"
                      title={!canAdmin ? ROLE_MIN_HINT.admin : t('dev.tip.deleteChannel')}
                      aria-label={t('dev.tip.deleteChannel')}
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>
                    <Button
                      variant="primary"
                      size="sm"
                      loading={busy}
                      disabled={!canEngineer}
                      title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                      icon={<Save className="w-3.5 h-3.5" />}
                      onClick={() => void saveChannel()}
                    >
                      {t('dev.saveAndApply')}
                    </Button>
                  </div>
                )}
              </div>

              <div className="px-4 md:px-6">
                <Tabs<'connection' | 'tags' | 'diagnostics'>
                  activeId={activeTab}
                  onChange={setActiveTab}
                  items={[
                    { id: 'connection', label: t('dev.tab.connection') },
                    { id: 'tags', label: t('dev.tab.tags', { n: selectedTags.length }) },
                    { id: 'diagnostics', label: t('dev.tab.diagnostics') },
                  ]}
                />
              </div>

              {activeTab === 'connection' && (
                <ChannelConnectionTab
                  draft={draft}
                  onChangeDraft={setDraft}
                  portText={portText}
                  onPortChange={setPortText}
                  pollText={pollText}
                  onPollChange={setPollText}
                  status={statusOf(draft.id)}
                  readOnly={readOnly}
                  canEngineer={canEngineer}
                  canAdmin={canAdmin}
                  testBusy={testBusy}
                  testResult={testResult}
                  onRunTest={() => void runConnectionTest()}
                  resetCursorBusy={resetCursorBusy}
                  rdbCursor={rdbCursor}
                  onResetRdbCursor={() => void handleResetRdbCursor()}
                  onCalibrateRdbCursor={(v) => void handleCalibrateRdbCursor(v)}
                />
              )}

              {activeTab === 'tags' && (
                <ChannelTagsTab
                  tags={selectedTags}
                  liveValues={liveValues}
                  readOnly={readOnly}
                  canEngineer={canEngineer}
                  isRdbProtocol={draft.protocol === 'SQL / RDB'}
                  onOpenRdbImporter={() => setIsRdbImporterOpen(true)}
                  isHttpProtocol={draft.protocol === 'HTTP / REST API' && draft.params.mode !== 'webhook'}
                  onOpenHttpImporter={() => setIsHttpImporterOpen(true)}
                  isOpcuaProtocol={draft.protocol === 'OPC UA'}
                  onOpenOpcuaBrowser={() => setIsOpcuaBrowserOpen(true)}
                  onOpenApplyTemplate={() => setApplyTplModal({ mode: 'append_tags' })}
                  onBatchEditTags={(ids) => setBatchEditIds(ids)}
                  onBatchDeleteTags={(ids) => void handleBatchDeleteTags(ids)}
                  onOpenCsvWizard={() => setIsCsvWizardOpen(true)}
                  onExportCsv={exportTagsCsv}
                  onAddTag={openTagAdd}
                  onEditTag={(tag) => openTagModal('edit', tag)}
                  onDeleteTag={(id, name) => void removeTag(id, name)}
                />
              )}

              {activeTab === 'diagnostics' && (
                <ChannelFramesTab
                  channelName={selected.name}
                  protocol={selected.protocol}
                  frames={frames}
                  framesPaused={framesPaused}
                  onTogglePause={() => setFramesPaused((p) => !p)}
                  onClearFrames={() => {
                    void clearChannelFrames(selected.id)
                      .then(() => setFrames([]))
                      .catch((e) => toast(e instanceof Error ? e.message : String(e), false));
                  }}
                  readOnly={readOnly}
                  canOperator={canOperator}
                />
              )}
            </>
          )}
        </div>
      )}

      {/* 新增通道弹窗 */}
      <Modal
        open={isAddOpen}
        onClose={() => setIsAddOpen(false)}
        title={
          <span className="inline-flex items-center gap-2">
            <Radio className="w-4 h-4 text-indigo-600 dark:text-indigo-400" /> {t('dev.addChannel')}
          </span>
        }
        maxWidthClass="max-w-md"
        footer={
          <>
            <Button variant="secondary" size="sm" onClick={() => setIsAddOpen(false)}>
              {t('dev.common.cancel')}
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={busy}
              disabled={!newChannel.name.trim()}
              icon={<Plus className="w-4 h-4" />}
              onClick={() => void addChannel()}
            >
              {t('dev.createAndConnect')}
            </Button>
          </>
        }
      >
        <div className="space-y-4">
          {templates.length > 0 && (
            <div>
              <label htmlFor="new-ch-tpl" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.tpl.quickTemplateLabel')}
              </label>
              <select
                id="new-ch-tpl"
                value={quickTemplateId}
                onChange={(e) => {
                  const id = e.target.value;
                  setQuickTemplateId(id);
                  const found = templates.find((item) => item.id === id);
                  if (found) {
                    setNewChannel((prev) => ({
                      ...prev,
                      protocol: found.protocol as Protocol,
                      portText: String(found.defaultPort || PROTOCOL_CONFIGS[found.protocol as Protocol]?.defaultPort || 502),
                    }));
                  }
                }}
                className="w-full px-3 py-2 border border-violet-300 dark:border-violet-500/40 rounded-md text-xs font-medium bg-violet-50/50 dark:bg-violet-500/10 text-slate-800 dark:text-slate-100"
              >
                <option value="">{t('dev.tpl.quickTemplateNone')}</option>
                {templates.map((tpl) => (
                  <option key={tpl.id} value={tpl.id}>
                    [{tpl.protocol}] {tpl.name} ({t('dev.tpl.tagCount', { n: tpl.tags.length })})
                  </option>
                ))}
              </select>
            </div>
          )}
          <div>
            <label htmlFor="new-ch-name" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
              {t('dev.field.channelName')}
            </label>
            <input
              id="new-ch-name"
              value={newChannel.name}
              onChange={(e) => setNewChannel({ ...newChannel, name: e.target.value })}
              placeholder={t('dev.field.channelNamePlaceholder')}
              className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
            />
          </div>
          <div>
            <label htmlFor="new-ch-proto" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
              {t('dev.field.protocol')}
            </label>
            <select
              id="new-ch-proto"
              value={newChannel.protocol}
              onChange={(e) => {
                const protocol = e.target.value as Protocol;
                const schemaPort = getParamSchema(protocol).find((f) => f.key === 'port');
                setNewChannel({
                  ...newChannel,
                  protocol,
                  portText: String(Number(PROTOCOL_CONFIGS[protocol].defaultPort) || Number(schemaPort?.default ?? 502)),
                });
              }}
              className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm font-medium bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100"
            >
              {Object.values(PROTOCOL_CONFIGS).map((m) => (
                <option key={m.name} value={m.name}>{t('dev.protocolDefaultPort', { name: m.name, port: m.defaultPort })}</option>
              ))}
            </select>
            <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1">{PROTOCOL_CONFIGS[newChannel.protocol].description}</p>
          </div>
          <div className="grid grid-cols-2 gap-4">
            <div>
              <label htmlFor="new-ch-host" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.hostAddress')}
              </label>
              <input
                id="new-ch-host"
                value={newChannel.host}
                onChange={(e) => setNewChannel({ ...newChannel, host: e.target.value })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono"
              />
            </div>
            <div>
              <label htmlFor="new-ch-port" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.common.port')}
              </label>
              <input
                id="new-ch-port"
                type="text"
                inputMode="numeric"
                value={newChannel.portText}
                onChange={(e) => setNewChannel({ ...newChannel, portText: e.target.value })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums"
              />
            </div>
          </div>
          <div className="px-3 py-2 rounded-md bg-amber-50 dark:bg-amber-500/15 border border-amber-200 dark:border-amber-500/35 text-[11px] text-amber-800 dark:text-amber-300 flex items-start gap-2">
            <AlertTriangle className="w-3.5 h-3.5 mt-0.5 shrink-0" />
            {t('dev.addChannelHint')}
          </div>
        </div>
      </Modal>

      {/* 位号新增/编辑弹窗 */}
      <Modal
        open={Boolean(tagModal)}
        onClose={() => setTagModal(null)}
        title={tagModal?.mode === 'add' ? t('dev.tags.addTag') : t('dev.tags.editTag')}
        maxWidthClass="max-w-lg"
        footer={
          <>
            <Button variant="secondary" size="sm" onClick={() => setTagModal(null)}>
              {t('dev.common.cancel')}
            </Button>
            <Button
              variant="primary"
              size="sm"
              loading={busy}
              disabled={!tagModal?.draft.name || !tagModal?.draft.address}
              icon={<Save className="w-3.5 h-3.5" />}
              onClick={() => void submitTag()}
            >
              {t('dev.saveHotReload')}
            </Button>
          </>
        }
      >
        {tagModal && (
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <div className="sm:col-span-2">
              <label htmlFor="tag-name" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.tagName')}
              </label>
              <input
                id="tag-name"
                value={tagModal.draft.name}
                onChange={(e) => setTagModal({ ...tagModal, draft: { ...tagModal.draft, name: e.target.value } })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
              />
            </div>
            <div className="sm:col-span-2">
              <label htmlFor="tag-addr" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.protocolAddress')}
                <span className="ml-2 text-[11px] text-slate-500 dark:text-slate-400 font-normal">
                  {t('dev.field.addressSyntax', { syntax: meta?.addressSyntaxHelp ?? '' })}
                </span>
              </label>
              <input
                id="tag-addr"
                value={tagModal.draft.address}
                onChange={(e) => {
                  setTagModal({ ...tagModal, draft: { ...tagModal.draft, address: e.target.value } });
                  const v = validateAddress((selected?.protocol ?? 'Modbus TCP') as Protocol, e.target.value, lang);
                  setTagAddrError(v.ok ? null : (v.error ?? t('dev.addrInvalid')));
                }}
                className={`w-full px-3 py-2 border rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 ${
                  tagAddrError
                    ? 'border-rose-400 bg-rose-50 dark:bg-rose-500/15 text-slate-900 dark:text-slate-100'
                    : tagModal.draft.address.trim()
                      ? 'border-emerald-400 bg-emerald-50/40 dark:bg-emerald-500/10 text-slate-900 dark:text-slate-100'
                      : 'border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100'
                }`}
              />
              {tagAddrError ? (
                <p className="text-[11px] text-rose-600 dark:text-rose-400 mt-1">✗ {tagAddrError}</p>
              ) : tagModal.draft.address.trim() ? (
                <p className="text-[11px] text-emerald-600 dark:text-emerald-400 mt-1">✓ {t('dev.addrValid')}</p>
              ) : null}
            </div>
            <div>
              <label htmlFor="tag-type" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.dataType')}
              </label>
              <select
                id="tag-type"
                value={tagModal.draft.dataType}
                onChange={(e) => setTagModal({ ...tagModal, draft: { ...tagModal.draft, dataType: e.target.value } })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm font-medium bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100"
              >
                {TAG_DATA_TYPES.map((dt) => (
                  <option key={dt} value={dt}>{dt}</option>
                ))}
              </select>
            </div>
            <div>
              <label htmlFor="tag-unit" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.common.unit')}
              </label>
              <input
                id="tag-unit"
                value={tagModal.draft.unit}
                onChange={(e) => setTagModal({ ...tagModal, draft: { ...tagModal.draft, unit: e.target.value } })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm"
              />
            </div>
            <div>
              <label htmlFor="tag-scale" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.scale')}
              </label>
              <input
                id="tag-scale"
                type="text"
                inputMode="decimal"
                value={tagModal.scaleText}
                onChange={(e) => setTagModal({ ...tagModal, scaleText: e.target.value })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums"
              />
            </div>
            <div>
              <label htmlFor="tag-offset" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.offset')}
              </label>
              <input
                id="tag-offset"
                type="text"
                inputMode="decimal"
                value={tagModal.offsetText}
                onChange={(e) => setTagModal({ ...tagModal, offsetText: e.target.value })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums"
              />
            </div>
            <div>
              <label htmlFor="tag-engmin" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.engMin')}
              </label>
              <input
                id="tag-engmin"
                type="text"
                inputMode="decimal"
                value={tagModal.engMinText}
                onChange={(e) => setTagModal({ ...tagModal, engMinText: e.target.value })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums"
              />
            </div>
            <div>
              <label htmlFor="tag-engmax" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.engMax')}
              </label>
              <input
                id="tag-engmax"
                type="text"
                inputMode="decimal"
                value={tagModal.engMaxText}
                onChange={(e) => setTagModal({ ...tagModal, engMaxText: e.target.value })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm font-mono tabular-nums"
              />
            </div>
            <div className="sm:col-span-2">
              <label htmlFor="tag-desc" className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                {t('dev.field.description')}
              </label>
              <input
                id="tag-desc"
                value={tagModal.draft.description ?? ''}
                onChange={(e) => setTagModal({ ...tagModal, draft: { ...tagModal.draft, description: e.target.value } })}
                className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded-md text-sm"
              />
            </div>
          </div>
        )}
      </Modal>

      {/* RFC-4180 CSV 批量导入向导 */}
      {selected && (
        <CsvImportWizard
          open={isCsvWizardOpen}
          onClose={() => setIsCsvWizardOpen(false)}
          channel={selected}
          existingTagNames={existingTagNames}
          onImported={async (count) => {
            await loadConfig();
            toast(t('dev.toast.imported', { n: count }));
          }}
        />
      )}

      {/* SQL / RDB 从数据表导入位号向导 */}
      {selected && draft && draft.protocol === 'SQL / RDB' && (
        <RdbTableImporterModal
          open={isRdbImporterOpen}
          onClose={() => setIsRdbImporterOpen(false)}
          channel={selected}
          draft={draft}
          portText={portText}
          existingTags={selectedTags}
          onImported={async (count, appliedTable) => {
            if (appliedTable) {
              const nextParams = { ...draft.params, table: appliedTable };
              setDraft({ ...draft, params: nextParams });
              try {
                await updateChannel(selected.id, { params: nextParams });
              } catch {
                // ignore if user still needs to finish editing other connection params
              }
            }
            await loadConfig();
            toast(t('dev.rdb.importDone', { n: count }));
          }}
        />
      )}
      {/* HTTP / REST API 试探响应并导入位号向导 */}
      {selected && draft && draft.protocol === 'HTTP / REST API' && (
        <HttpResponseImporterModal
          open={isHttpImporterOpen}
          onClose={() => setIsHttpImporterOpen(false)}
          channel={selected}
          draft={draft}
          portText={portText}
          existingTags={selectedTags}
          onImported={async (count) => {
            await loadConfig();
            toast(t('dev.http.importDone', { n: count }));
          }}
        />
      )}
      {/* OPC UA 节点树懒加载浏览与批量导入向导 */}
      {selected && draft && draft.protocol === 'OPC UA' && (
        <OpcuaNodeBrowserModal
          open={isOpcuaBrowserOpen}
          onClose={() => setIsOpcuaBrowserOpen(false)}
          channel={selected}
          draft={draft}
          portText={portText}
          existingTags={selectedTags}
          onImported={async (count, skipped) => {
            await loadConfig();
            toast(t('dev.opcua.importDone', { n: count, skipped }));
          }}
        />
      )}

      {/* 位号多选原子批量编辑弹窗 */}
      <BatchEditTagsModal
        open={Boolean(batchEditIds && batchEditIds.length > 0)}
        onClose={() => setBatchEditIds(null)}
        tagIds={batchEditIds ?? []}
        onUpdated={async (count) => {
          await loadConfig();
          toast(t('dev.tags.batchUpdated', { n: count }));
        }}
      />

      {/* 设备点表模板套用（建通道 / 追加点位）弹窗 */}
      {applyTplModal && (
        <ApplyTemplateModal
          open
          onClose={() => setApplyTplModal(null)}
          mode={applyTplModal.mode}
          template={applyTplModal.template ?? null}
          templates={templates}
          targetChannel={selected ?? null}
          existingTags={selectedTags}
          onApplied={async (res) => {
            await loadConfig();
            if (res.mode === 'create_channel' && res.channel) {
              setListView('channels');
              setSelectedId(res.channel.id);
              toast(t('dev.tpl.applyCreateDone', { name: res.channel.name, n: res.createdCount }));
            } else {
              toast(t('dev.tpl.applyAppendDone', { n: res.createdCount, skipped: res.skipped }));
            }
          }}
        />
      )}

      {/* 保存自定义模板 / 从通道沉淀模板弹窗 */}
      {saveTplModal && (
        <SaveTemplateModal
          open
          onClose={() => setSaveTplModal(null)}
          mode={saveTplModal.mode}
          sourceChannel={saveTplModal.mode === 'from_channel' ? selected ?? null : null}
          initialTemplate={saveTplModal.initial ?? null}
          onSaved={async (saved) => {
            await loadTemplates();
            if (saveTplModal.mode === 'from_channel') {
              toast(t('dev.tpl.saveFromChannelDone', { name: saved.name, n: saved.tags.length }));
            } else {
              toast(t('dev.tpl.saved', { name: saved.name }));
            }
          }}
        />
      )}
    </div>
  );
}
