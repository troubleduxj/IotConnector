import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ChevronRight,
  ChevronDown,
  Folder,
  FolderOpen,
  Cpu,
  RefreshCw,
  Loader2,
  AlertTriangle,
  CheckSquare,
  Square,
  Trash2,
  Search,
  Sparkles,
  CornerDownRight,
} from 'lucide-react';
import {
  browseChannelOPCUA,
  createTagsBatch,
  type GatewayChannel,
  type GatewayTag,
  type OPCUABrowsedNode,
} from '../../api';
import { Modal, Button, Badge } from '../../components/ui';
import { TAG_DATA_TYPES } from '../../utils/csv';
import { useI18n } from '../../i18n';

export interface OpcuaNodeBrowserModalProps {
  open: boolean;
  onClose: () => void;
  channel: GatewayChannel;
  draft: GatewayChannel;
  portText: string;
  existingTags: GatewayTag[];
  onImported: (createdCount: number, skippedCount: number) => Promise<void>;
}

interface StagedOpcuaTag {
  node: OPCUABrowsedNode;
  tagName: string;
  dataType: string;
  unit: string;
}

function formatSamplePreview(v: unknown): string {
  if (v === null || v === undefined) return '—';
  if (typeof v === 'boolean') return v ? 'true' : 'false';
  if (typeof v === 'number') return Number.isInteger(v) ? String(v) : Number(v.toFixed(4)).toString();
  if (typeof v === 'object') {
    try {
      return JSON.stringify(v);
    } catch {
      return String(v);
    }
  }
  const s = String(v);
  return s.length > 36 ? `${s.slice(0, 36)}…` : s;
}

function sanitizeTagSegment(name: string): string {
  const cleaned = name.trim().replace(/\s+/g, '_');
  return cleaned || 'Tag';
}

export default function OpcuaNodeBrowserModal({
  open,
  onClose,
  channel,
  draft,
  portText,
  existingTags,
  onImported,
}: OpcuaNodeBrowserModalProps): React.JSX.Element {
  const { t } = useI18n();
  const [rootNodeId, setRootNodeId] = useState('i=85');
  const [jumpInput, setJumpInput] = useState('i=85');
  const [filterText, setFilterText] = useState('');
  const [includeValues, setIncludeValues] = useState(true);
  const [childrenMap, setChildrenMap] = useState<Record<string, OPCUABrowsedNode[]>>({});
  const [truncatedMap, setTruncatedMap] = useState<Record<string, boolean>>({});
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [loadingMap, setLoadingMap] = useState<Record<string, boolean>>({});
  const [error, setError] = useState<string | null>(null);
  const [staged, setStaged] = useState<Record<string, StagedOpcuaTag>>({});
  const [importing, setImporting] = useState(false);
  const wasOpenRef = useRef(false);

  const existingByAddr = useMemo(
    () => new Set(existingTags.map((tg) => tg.address.trim().toLowerCase())),
    [existingTags],
  );
  const existingByName = useMemo(
    () => new Set(existingTags.map((tg) => tg.name.trim().toLowerCase())),
    [existingTags],
  );

  const requestBase = useMemo(() => {
    const parsedPort = Number(portText);
    return {
      host: draft.host,
      port: Number.isInteger(parsedPort) && parsedPort > 0 && parsedPort <= 65535 ? parsedPort : channel.port,
      params: draft.params,
    };
  }, [draft.host, draft.params, portText, channel.port]);

  const loadChildren = useCallback(
    async (nodeId: string, opts?: { includeVals?: boolean; filter?: string }): Promise<void> => {
      const target = nodeId.trim() || 'i=85';
      setLoadingMap((prev) => ({ ...prev, [target]: true }));
      setError(null);
      try {
        const res = await browseChannelOPCUA(channel.id, {
          ...requestBase,
          nodeId: target,
          maxNodes: 200,
          includeValues: opts?.includeVals ?? includeValues,
          filter: opts?.filter ?? '',
        });
        setChildrenMap((prev) => ({ ...prev, [target]: res.nodes }));
        setTruncatedMap((prev) => ({ ...prev, [target]: res.truncated }));
      } catch (e) {
        setError(e instanceof Error ? e.message : String(e));
      } finally {
        setLoadingMap((prev) => ({ ...prev, [target]: false }));
      }
    },
    [channel.id, includeValues, requestBase],
  );

  const navigateRoot = useCallback(
    (nextRoot: string) => {
      const trimmed = nextRoot.trim() || 'i=85';
      setRootNodeId(trimmed);
      setJumpInput(trimmed);
      setExpanded({});
      void loadChildren(trimmed);
    },
    [loadChildren],
  );

  useEffect(() => {
    if (open && !wasOpenRef.current) {
      setError(null);
      setStaged({});
      setExpanded({});
      setChildrenMap({});
      setTruncatedMap({});
      setFilterText('');
      setRootNodeId('i=85');
      setJumpInput('i=85');
      void loadChildren('i=85');
    }
    wasOpenRef.current = open;
  }, [open, loadChildren]);

  const toggleExpand = (node: OPCUABrowsedNode): void => {
    const isExp = Boolean(expanded[node.nodeId]);
    if (isExp) {
      setExpanded((prev) => ({ ...prev, [node.nodeId]: false }));
      return;
    }
    setExpanded((prev) => ({ ...prev, [node.nodeId]: true }));
    if (!childrenMap[node.nodeId]) {
      void loadChildren(node.nodeId);
    }
  };

  const makeUniqueName = useCallback(
    (displayName: string, currentStaged: Record<string, StagedOpcuaTag>): string => {
      const base = `${channel.name}.${sanitizeTagSegment(displayName)}`;
      const taken = new Set<string>(existingByName);
      for (const s of Object.values(currentStaged)) {
        taken.add(s.tagName.trim().toLowerCase());
      }
      if (!taken.has(base.toLowerCase())) return base;
      let seq = 2;
      while (taken.has(`${base}_${seq}`.toLowerCase())) {
        seq += 1;
      }
      return `${base}_${seq}`;
    },
    [channel.name, existingByName],
  );

  const toggleStageNode = (node: OPCUABrowsedNode): void => {
    if (existingByAddr.has(node.nodeId.trim().toLowerCase())) return;
    setStaged((prev) => {
      if (prev[node.nodeId]) {
        const next = { ...prev };
        delete next[node.nodeId];
        return next;
      }
      const dt = TAG_DATA_TYPES.includes((node.suggestedDataType ?? '') as (typeof TAG_DATA_TYPES)[number])
        ? (node.suggestedDataType as string)
        : 'Float';
      return {
        ...prev,
        [node.nodeId]: {
          node,
          tagName: makeUniqueName(node.displayName, prev),
          dataType: dt,
          unit: '',
        },
      };
    });
  };

  const selectAllVarsUnder = (parentNodeId: string): void => {
    const kids = childrenMap[parentNodeId] ?? [];
    const vars = kids.filter(
      (n) => n.nodeClass === 'Variable' && !existingByAddr.has(n.nodeId.trim().toLowerCase()),
    );
    if (vars.length === 0) return;
    setStaged((prev) => {
      const next = { ...prev };
      for (const node of vars) {
        if (next[node.nodeId]) continue;
        const dt = TAG_DATA_TYPES.includes((node.suggestedDataType ?? '') as (typeof TAG_DATA_TYPES)[number])
          ? (node.suggestedDataType as string)
          : 'Float';
        next[node.nodeId] = {
          node,
          tagName: makeUniqueName(node.displayName, next),
          dataType: dt,
          unit: '',
        };
      }
      return next;
    });
  };

  const stagedList = useMemo(() => Object.values(staged), [staged]);

  const executeBatchImport = async (): Promise<void> => {
    const valid = stagedList.filter((s) => s.tagName.trim());
    if (valid.length === 0 || importing) return;
    setImporting(true);
    setError(null);
    try {
      const res = await createTagsBatch({
        channelId: channel.id,
        skipDuplicates: true,
        tags: valid.map((item) => ({
          channelId: channel.id,
          name: item.tagName.trim(),
          address: item.node.nodeId,
          dataType: item.dataType,
          unit: item.unit.trim(),
          scale: 1,
          offset: 0,
          description:
            item.node.description ||
            `OPC UA ${item.node.displayName}${item.node.dataTypeName ? ` (${item.node.dataTypeName})` : ''}`,
        })),
      });
      await onImported(res.createdCount, res.skipped);
      onClose();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setImporting(false);
    }
  };

  const lowerFilter = filterText.trim().toLowerCase();
  const matchesFilter = (n: OPCUABrowsedNode): boolean => {
    if (!lowerFilter) return true;
    return (
      n.displayName.toLowerCase().includes(lowerFilter) ||
      n.browseName.toLowerCase().includes(lowerFilter) ||
      n.nodeId.toLowerCase().includes(lowerFilter)
    );
  };

  const renderTreeNodes = (parentId: string, depth: number): React.ReactNode => {
    const rawList = childrenMap[parentId] ?? [];
    const list = depth === 0 && lowerFilter ? rawList.filter((n) => n.hasChildren || matchesFilter(n)) : rawList;
    if (loadingMap[parentId] && rawList.length === 0) {
      return (
        <div className="flex items-center gap-2 py-3 px-3 text-xs text-slate-500 dark:text-slate-400">
          <Loader2 className="w-3.5 h-3.5 animate-spin text-indigo-500" />
          <span>Loading {parentId}...</span>
        </div>
      );
    }
    if (list.length === 0) {
      return (
        <div className="py-3 px-3 text-xs text-slate-400 dark:text-slate-500" style={{ paddingLeft: `${12 + depth * 16}px` }}>
          {t('dev.opcua.emptyTree')}
        </div>
      );
    }

    return (
      <div>
        {truncatedMap[parentId] && (
          <div className="mx-2 my-1 px-2.5 py-1.5 rounded bg-amber-50 dark:bg-amber-500/15 border border-amber-200 dark:border-amber-500/30 text-[11px] text-amber-800 dark:text-amber-300">
            {t('dev.opcua.truncatedHint', { n: rawList.length })}
          </div>
        )}
        {list.map((node) => {
          const isFolder = node.hasChildren;
          const isExp = Boolean(expanded[node.nodeId]);
          const isLoading = Boolean(loadingMap[node.nodeId]);
          const isMapped = existingByAddr.has(node.nodeId.trim().toLowerCase());
          const isStaged = Boolean(staged[node.nodeId]);
          const folderKids = childrenMap[node.nodeId];
          const selectableFolderVarCount = folderKids
            ? folderKids.filter(
                (k) => k.nodeClass === 'Variable' && !existingByAddr.has(k.nodeId.trim().toLowerCase()),
              ).length
            : 0;

          return (
            <div key={node.nodeId}>
              <div
                style={{ paddingLeft: `${8 + depth * 16}px` }}
                className={`group flex items-center gap-1.5 pr-2 py-1.5 text-xs border-b border-slate-100 dark:border-slate-800/70 transition-colors ${
                  isStaged
                    ? 'bg-indigo-50/70 dark:bg-indigo-500/15'
                    : 'hover:bg-slate-50 dark:hover:bg-slate-800/60'
                }`}
              >
                {isFolder ? (
                  <button
                    type="button"
                    onClick={() => toggleExpand(node)}
                    className="flex items-center gap-1.5 flex-1 min-w-0 text-left"
                  >
                    {isLoading ? (
                      <Loader2 className="w-3.5 h-3.5 animate-spin text-indigo-500 shrink-0" />
                    ) : isExp ? (
                      <ChevronDown className="w-3.5 h-3.5 text-slate-400 shrink-0" />
                    ) : (
                      <ChevronRight className="w-3.5 h-3.5 text-slate-400 shrink-0" />
                    )}
                    {isExp ? (
                      <FolderOpen className="w-3.5 h-3.5 text-amber-500 shrink-0" />
                    ) : (
                      <Folder className="w-3.5 h-3.5 text-amber-500 shrink-0" />
                    )}
                    <span className="font-semibold text-slate-800 dark:text-slate-100 truncate">
                      {node.displayName}
                    </span>
                    <span className="text-[10px] font-mono text-slate-400 dark:text-slate-500 truncate">
                      {node.nodeId}
                    </span>
                  </button>
                ) : (
                  <button
                    type="button"
                    disabled={isMapped}
                    onClick={() => toggleStageNode(node)}
                    className="flex items-center gap-1.5 flex-1 min-w-0 text-left disabled:opacity-55 disabled:cursor-not-allowed"
                  >
                    {isStaged ? (
                      <CheckSquare className="w-3.5 h-3.5 text-indigo-600 dark:text-indigo-400 shrink-0" />
                    ) : (
                      <Square className="w-3.5 h-3.5 text-slate-400 shrink-0" />
                    )}
                    <Cpu className="w-3.5 h-3.5 text-indigo-500 dark:text-indigo-400 shrink-0" />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <span className="font-medium text-slate-800 dark:text-slate-100 truncate">
                          {node.displayName}
                        </span>
                        {node.suggestedDataType && (
                          <Badge tone="info">{node.suggestedDataType}</Badge>
                        )}
                        <Badge tone={node.writable ? 'warn' : 'neutral'}>
                          {node.writable ? t('dev.opcua.writable') : t('dev.opcua.readonly')}
                        </Badge>
                        {isMapped && <Badge tone="good">{t('dev.opcua.alreadyMapped')}</Badge>}
                      </div>
                      <div className="flex items-center gap-2 text-[10px] font-mono text-slate-500 dark:text-slate-400 truncate mt-0.5">
                        <span className="truncate">{node.nodeId}</span>
                        {includeValues && node.sampleValue !== undefined && (
                          <span className="text-emerald-700 dark:text-emerald-300 font-semibold shrink-0">
                            = {formatSamplePreview(node.sampleValue)}
                          </span>
                        )}
                      </div>
                    </div>
                  </button>
                )}

                {isFolder && isExp && selectableFolderVarCount > 0 && (
                  <button
                    type="button"
                    onClick={() => selectAllVarsUnder(node.nodeId)}
                    title={t('dev.opcua.selectFolderVars')}
                    className="px-1.5 py-0.5 text-[10px] font-bold text-indigo-700 dark:text-indigo-300 bg-indigo-50 dark:bg-indigo-500/20 border border-indigo-200 dark:border-indigo-500/40 rounded hover:bg-indigo-100 dark:hover:bg-indigo-500/30 shrink-0"
                  >
                    +{selectableFolderVarCount}
                  </button>
                )}
              </div>

              {isFolder && isExp && renderTreeNodes(node.nodeId, depth + 1)}
            </div>
          );
        })}
      </div>
    );
  };

  const rootVarsCount = (childrenMap[rootNodeId] ?? []).filter(
    (k) => k.nodeClass === 'Variable' && !existingByAddr.has(k.nodeId.trim().toLowerCase()),
  ).length;

  return (
    <Modal
      open={open}
      onClose={() => {
        if (!importing) onClose();
      }}
      title={
        <span className="inline-flex items-center gap-2">
          <Sparkles className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
          {t('dev.opcua.browserTitle')} · {channel.name}
        </span>
      }
      subtitle={t('dev.opcua.browserSubtitle')}
      maxWidthClass="max-w-5xl"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={onClose} disabled={importing}>
            {t('common.cancel')}
          </Button>
          <Button
            variant="primary"
            size="sm"
            loading={importing}
            disabled={stagedList.length === 0 || importing}
            onClick={() => void executeBatchImport()}
          >
            {t('dev.opcua.importAction', { n: stagedList.length })}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        {/* 顶栏：快捷根节点 + 跳转 + 过滤 + 实时值开关 */}
        <div className="flex flex-wrap items-center gap-2 pb-2 border-b border-slate-200 dark:border-slate-800">
          <div className="flex items-center gap-1">
            {[
              { id: 'i=85', label: t('dev.opcua.rootObjects') },
              { id: 'i=2253', label: t('dev.opcua.rootServer') },
              { id: 'i=84', label: t('dev.opcua.rootTop') },
            ].map((item) => (
              <button
                key={item.id}
                type="button"
                onClick={() => navigateRoot(item.id)}
                className={`px-2 py-1 text-[11px] font-bold rounded border transition-colors ${
                  rootNodeId === item.id
                    ? 'bg-indigo-600 text-white border-indigo-600'
                    : 'bg-slate-50 dark:bg-slate-800 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700 hover:bg-slate-100 dark:hover:bg-slate-700'
                }`}
              >
                {item.label}
              </button>
            ))}
          </div>

          <div className="flex items-center gap-1 flex-1 min-w-[200px]">
            <input
              type="text"
              value={jumpInput}
              onChange={(e) => setJumpInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') navigateRoot(jumpInput);
              }}
              placeholder={t('dev.opcua.jumpNodePlaceholder')}
              className="flex-1 px-2.5 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs font-mono focus:outline-none focus:border-indigo-500"
            />
            <button
              type="button"
              onClick={() => navigateRoot(jumpInput)}
              className="inline-flex items-center gap-1 px-2.5 py-1 text-xs font-bold rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700"
            >
              <CornerDownRight className="w-3 h-3" /> {t('dev.opcua.jumpAction')}
            </button>
          </div>

          <label className="inline-flex items-center gap-1.5 text-xs text-slate-600 dark:text-slate-300 cursor-pointer select-none">
            <input
              type="checkbox"
              checked={includeValues}
              onChange={(e) => {
                setIncludeValues(e.target.checked);
                void loadChildren(rootNodeId, { includeVals: e.target.checked });
              }}
              className="rounded border-slate-300 text-indigo-600 focus:ring-indigo-500"
            />
            {t('dev.opcua.includeValues')}
          </label>

          <button
            type="button"
            onClick={() => void loadChildren(rootNodeId)}
            disabled={Boolean(loadingMap[rootNodeId])}
            className="inline-flex items-center gap-1 px-2.5 py-1 text-xs font-bold rounded border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40"
          >
            <RefreshCw className={`w-3 h-3 ${loadingMap[rootNodeId] ? 'animate-spin' : ''}`} />
          </button>
        </div>

        {error && (
          <div className="px-3 py-2 rounded-lg border border-rose-300 dark:border-rose-500/40 bg-rose-50 dark:bg-rose-500/15 text-xs text-rose-700 dark:text-rose-300 flex items-center gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span className="break-all">{error}</span>
          </div>
        )}

        {/* 双栏主区域 */}
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
          {/* 左栏：懒加载节点树 */}
          <div className="lg:col-span-6 border border-slate-200 dark:border-slate-700 rounded-lg overflow-hidden flex flex-col bg-white dark:bg-slate-900">
            <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/80 border-b border-slate-200 dark:border-slate-700 flex items-center justify-between gap-2">
              <span className="text-xs font-bold text-slate-700 dark:text-slate-200">
                {t('dev.opcua.treePaneTitle')}
              </span>
              {rootVarsCount > 0 && (
                <button
                  type="button"
                  onClick={() => selectAllVarsUnder(rootNodeId)}
                  className="text-[11px] font-bold text-indigo-600 dark:text-indigo-400 hover:underline"
                >
                  {t('dev.opcua.selectFolderVars')} ({rootVarsCount})
                </button>
              )}
            </div>
            <div className="p-2 border-b border-slate-100 dark:border-slate-800">
              <div className="relative">
                <Search className="w-3.5 h-3.5 text-slate-400 absolute left-2.5 top-2" />
                <input
                  type="text"
                  value={filterText}
                  onChange={(e) => setFilterText(e.target.value)}
                  placeholder={t('dev.opcua.filterPlaceholder')}
                  className="w-full pl-8 pr-2.5 py-1 border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs focus:outline-none focus:border-indigo-500"
                />
              </div>
            </div>
            <div className="h-[360px] overflow-y-auto">{renderTreeNodes(rootNodeId, 0)}</div>
          </div>

          {/* 右栏：已选待导入位号表 */}
          <div className="lg:col-span-6 border border-slate-200 dark:border-slate-700 rounded-lg overflow-hidden flex flex-col bg-white dark:bg-slate-900">
            <div className="px-3 py-2 bg-slate-50 dark:bg-slate-800/80 border-b border-slate-200 dark:border-slate-700 flex items-center justify-between gap-2">
              <span className="text-xs font-bold text-slate-700 dark:text-slate-200">
                {t('dev.opcua.selectedPaneTitle', { n: stagedList.length })}
              </span>
              {stagedList.length > 0 && (
                <button
                  type="button"
                  onClick={() => setStaged({})}
                  className="text-[11px] font-semibold text-rose-600 dark:text-rose-400 hover:underline"
                >
                  {t('dev.opcua.clearSelected')}
                </button>
              )}
            </div>
            <div className="h-[404px] overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800">
              {stagedList.length === 0 ? (
                <div className="h-full flex items-center justify-center p-6 text-center text-xs text-slate-400 dark:text-slate-500">
                  {t('dev.opcua.emptySelected')}
                </div>
              ) : (
                stagedList.map((item) => (
                  <div key={item.node.nodeId} className="p-2.5 space-y-1.5 hover:bg-slate-50/70 dark:hover:bg-slate-800/40">
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[11px] font-mono text-slate-500 dark:text-slate-400 truncate">
                        {item.node.nodeId}
                      </span>
                      <div className="flex items-center gap-1.5 shrink-0">
                        {item.node.sampleValue !== undefined && (
                          <span className="text-[10px] font-mono text-emerald-700 dark:text-emerald-300">
                            {formatSamplePreview(item.node.sampleValue)}
                          </span>
                        )}
                        <button
                          type="button"
                          onClick={() =>
                            setStaged((prev) => {
                              const next = { ...prev };
                              delete next[item.node.nodeId];
                              return next;
                            })
                          }
                          aria-label={t('common.delete')}
                          className="p-1 text-slate-400 hover:text-rose-600 dark:hover:text-rose-400 rounded"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      </div>
                    </div>
                    <div className="grid grid-cols-12 gap-2">
                      <input
                        type="text"
                        value={item.tagName}
                        onChange={(e) =>
                          setStaged((prev) => ({
                            ...prev,
                            [item.node.nodeId]: { ...item, tagName: e.target.value },
                          }))
                        }
                        aria-label={t('dev.field.tagName')}
                        className="col-span-6 px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs font-mono focus:outline-none focus:border-indigo-500"
                      />
                      <select
                        value={item.dataType}
                        onChange={(e) =>
                          setStaged((prev) => ({
                            ...prev,
                            [item.node.nodeId]: { ...item, dataType: e.target.value },
                          }))
                        }
                        aria-label={t('dev.field.dataType')}
                        className="col-span-3 px-1.5 py-1 border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs"
                      >
                        {TAG_DATA_TYPES.map((dt) => (
                          <option key={dt} value={dt}>
                            {dt}
                          </option>
                        ))}
                      </select>
                      <input
                        type="text"
                        value={item.unit}
                        placeholder={t('dev.common.unit')}
                        onChange={(e) =>
                          setStaged((prev) => ({
                            ...prev,
                            [item.node.nodeId]: { ...item, unit: e.target.value },
                          }))
                        }
                        aria-label={t('dev.common.unit')}
                        className="col-span-3 px-2 py-1 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-800 dark:text-slate-100 rounded text-xs focus:outline-none focus:border-indigo-500"
                      />
                    </div>
                  </div>
                ))
              )}
            </div>
          </div>
        </div>
      </div>
    </Modal>
  );
}
