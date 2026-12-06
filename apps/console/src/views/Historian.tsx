import React, { useState, useEffect, useMemo, useRef } from 'react';
import {
  Calendar, RefreshCw, Layers, X, Sliders, Image, FileSpreadsheet, Clock, Sparkles, Check, Database,
} from 'lucide-react';
import {
  fetchConfig, fetchHistory, fetchDatabases,
  type DatabaseSink, type GatewayChannel, type GatewayTag, type HistorySeries,
} from '../api';
import { useRuntime } from '../store/runtime';
import { toast } from '../components/Toast';
import { promptDialog } from '../components/confirm';
import { downloadBlobCsv, escapeCsvCell } from '../utils/csv';
import { useI18n } from '../i18n';
import { useTheme } from '../theme';
import TagPickerSidebar from './historian/TagPickerSidebar';
import TrendChart from './historian/TrendChart';
import EnvelopeStatsTable from './historian/EnvelopeStatsTable';
import type { ActiveTagMeta, CurveType, DataPoint, ScalingMode, TagStat, TimePreset } from './historian/types';

/** 将 Date 格式化为 <input type="datetime-local"> 所需的本地时间字符串 YYYY-MM-DDTHH:mm */
export function formatLocalDateTimeInput(date: Date): string {
  const pad = (n: number): string => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

// 规范 §2.5 图表多曲线色板（8 色）
const TAG_COLORS = [
  '#4f46e5',
  '#059669',
  '#d97706',
  '#e11d48',
  '#0891b2',
  '#9333ea',
  '#ea580c',
  '#0d9488',
];

interface HistPreset { name: string; tagIds: string[] }
const PRESETS_KEY = 'fb_historian_presets';

function presetSpanMs(preset: TimePreset, customStart: string, customEnd: string): { start: number; end: number } {
  const end = Date.now();
  if (preset === 'custom') {
    return { start: Date.parse(customStart) || end - 3600_000, end: Date.parse(customEnd) || end };
  }
  const spans: Record<string, number> = {
    '15m': 15 * 60e3, '1h': 3600e3, '6h': 6 * 3600e3,
    '24h': 24 * 3600e3, '7d': 7 * 86400e3, '30d': 30 * 86400e3,
  };
  return { start: end - (spans[preset] ?? 3600e3), end };
}

export default function Historian() {
  const { t } = useI18n();
  const { isDark } = useTheme();
  const [selectedTagIds, setSelectedTagIds] = useState<string[]>([]);
  const initializedTagsRef = useRef(false);
  const [searchQuery, setSearchQuery] = useState('');
  const [selectedChannelFilter, setSelectedChannelFilter] = useState('All');
  const [tagVisibility, setTagVisibility] = useState<Record<string, boolean>>({});

  const [timePreset, setTimePreset] = useState<TimePreset>('1h');
  const [customStartDate, setCustomStartDate] = useState(() => {
    const d = new Date();
    d.setHours(d.getHours() - 1);
    return formatLocalDateTimeInput(d);
  });
  const [customEndDate, setCustomEndDate] = useState(() => formatLocalDateTimeInput(new Date()));
  const [samplingInterval, setSamplingInterval] = useState<'1s' | '5s' | '1m' | '5m'>('1m');
  const [isAutoRefresh, setIsAutoRefresh] = useState(false);
  const [refreshTrigger, setRefreshTrigger] = useState(0);

  const [scalingMode, setScalingMode] = useState<ScalingMode>('raw');
  const [curveType, setCurveType] = useState<CurveType>('monotone');
  const [showAreaGradient, setShowAreaGradient] = useState(true);
  const [showGrid, setShowGrid] = useState(true);
  const [isExporting, setIsExporting] = useState(false);
  const chartContainerRef = useRef<HTMLDivElement>(null);

  const [gatewayChannels, setGatewayChannels] = useState<GatewayChannel[]>([]);
  const [gatewayTags, setGatewayTags] = useState<GatewayTag[]>([]);
  const [readableSinks, setReadableSinks] = useState<DatabaseSink[]>([]);
  const [selectedSinkId, setSelectedSinkId] = useState<string>('');
  const [activeSourceId, setActiveSourceId] = useState<string>('');
  const channelNameById = useMemo(
    () => new Map(gatewayChannels.map((c) => [c.id, c.name])),
    [gatewayChannels],
  );
  const chLabel = (id: string): string => channelNameById.get(id) ?? id;

  const parseHashTags = (): string[] => {
    const qIndex = window.location.hash.indexOf('?');
    if (qIndex < 0) return [];
    const params = new URLSearchParams(window.location.hash.slice(qIndex + 1));
    const raw = params.get('tags');
    if (!raw) return [];
    return raw.split(',').map((s) => s.trim()).filter(Boolean).slice(0, 8);
  };

  useEffect(() => {
    fetchConfig()
      .then((cfg) => {
        const list = cfg.tags ?? [];
        setGatewayChannels(cfg.channels ?? []);
        setGatewayTags(list);
        if (!initializedTagsRef.current && list.length > 0) {
          initializedTagsRef.current = true;
          const deepLinked = parseHashTags().filter((id) => list.some((tg) => tg.id === id));
          if (deepLinked.length > 0) {
            setSelectedTagIds(deepLinked);
            return;
          }
          const numeric = list.filter((tg) => tg.dataType !== 'Bool' && tg.dataType !== 'String');
          const defaults = (numeric.length > 0 ? numeric : list).slice(0, 3).map((tg) => tg.id);
          setSelectedTagIds((prev) => (prev.length > 0 ? prev : defaults));
        }
      })
      .catch(() => setGatewayTags([]));
    fetchDatabases()
      .then((res) => {
        setReadableSinks((res.sinks ?? []).filter((s) => s.enabled && s.status.capabilities.read));
      })
      .catch(() => undefined);
  }, []);

  useEffect(() => {
    const onHashChange = (): void => {
      const deepLinked = parseHashTags().filter((id) => gatewayTags.some((tg) => tg.id === id));
      if (deepLinked.length > 0) setSelectedTagIds(deepLinked);
    };
    window.addEventListener('hashchange', onHashChange);
    return () => window.removeEventListener('hashchange', onHashChange);
  }, [gatewayTags]);

  const channels = useMemo(() => ['All', ...Array.from(new Set(gatewayTags.map((tg) => tg.channelId)))], [gatewayTags]);

  const filteredAvailableTags = useMemo(() => {
    const q = searchQuery.toLowerCase();
    return gatewayTags.filter((tag) => {
      const matchSearch =
        tag.name.toLowerCase().includes(q) ||
        tag.channelId.toLowerCase().includes(q) ||
        chLabel(tag.channelId).toLowerCase().includes(q) ||
        tag.dataType.toLowerCase().includes(q);
      const matchChannel = selectedChannelFilter === 'All' || tag.channelId === selectedChannelFilter;
      return matchSearch && matchChannel;
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [gatewayTags, searchQuery, selectedChannelFilter, channelNameById]);

  const TAG_PAGE_SIZE = 8;
  const [tagPage, setTagPage] = useState(0);
  const tagTotalPages = Math.max(1, Math.ceil(filteredAvailableTags.length / TAG_PAGE_SIZE));
  const safeTagPage = Math.min(tagPage, tagTotalPages - 1);
  const pagedTags = useMemo(
    () => filteredAvailableTags.slice(safeTagPage * TAG_PAGE_SIZE, (safeTagPage + 1) * TAG_PAGE_SIZE),
    [filteredAvailableTags, safeTagPage],
  );
  useEffect(() => {
    setTagPage(0);
  }, [searchQuery, selectedChannelFilter]);

  const activeTags = useMemo<ActiveTagMeta[]>(
    () =>
      selectedTagIds
        .map((id, index) => {
          const tag = gatewayTags.find((tg) => tg.id === id);
          if (!tag) return null;
          return {
            id: tag.id,
            name: tag.name,
            channel: tag.channelId,
            dataType: tag.dataType,
            unit: tag.unit,
            color: TAG_COLORS[index % TAG_COLORS.length],
          };
        })
        .filter((item): item is ActiveTagMeta => item !== null),
    [selectedTagIds, gatewayTags],
  );

  const handleToggleTag = (id: string) => {
    setSelectedTagIds((prev) => {
      if (prev.includes(id)) {
        if (prev.length === 1) {
          toast(t('hist.limit.minOne'));
          return prev;
        }
        return prev.filter((tId) => tId !== id);
      }
      if (prev.length >= 8) {
        toast(t('hist.limit.max8'));
        return prev;
      }
      return [...prev, id];
    });
  };

  const handleToggleVisibility = (tagId: string) => {
    setTagVisibility((prev) => ({
      ...prev,
      [tagId]: prev[tagId] === undefined ? false : !prev[tagId],
    }));
  };

  const liveValues = useRuntime((s) => s.liveValues);
  const [historyData, setHistoryData] = useState<HistorySeries[] | null>(null);
  const [isLoading, setIsLoading] = useState(false);
  const [dataError, setDataError] = useState<string | null>(null);

  const samplingSec = timePreset === 'custom'
    ? { '1s': 1, '5s': 5, '1m': 60, '5m': 300 }[samplingInterval]
    : undefined;

  useEffect(() => {
    if (!selectedTagIds.length) return;
    const controller = new AbortController();
    const { start, end } = presetSpanMs(timePreset, customStartDate, customEndDate);
    setIsLoading(true);
    setDataError(null);
    fetchHistory(selectedTagIds, start, end, samplingSec, controller.signal, selectedSinkId || undefined)
      .then((res) => {
        setHistoryData(res.series);
        if (res.source) setActiveSourceId(res.source);
      })
      .catch((e) => {
        if (e.name === 'AbortError') return;
        setDataError(String(e.message ?? e));
        setHistoryData(null);
      })
      .finally(() => setIsLoading(false));
    return () => controller.abort();
  }, [selectedTagIds, timePreset, customStartDate, customEndDate, samplingSec, refreshTrigger, selectedSinkId]);

  useEffect(() => {
    if (!isAutoRefresh) return;
    const interval = setInterval(() => setRefreshTrigger((prev) => prev + 1), 5000);
    return () => clearInterval(interval);
  }, [isAutoRefresh]);

  const windowSpanH =
    (presetSpanMs(timePreset, customStartDate, customEndDate).end -
      presetSpanMs(timePreset, customStartDate, customEndDate).start) /
    3600e3;

  const chartData = useMemo<DataPoint[]>(() => {
    if (!historyData) return [];
    const bucketFmt: Intl.DateTimeFormatOptions =
      windowSpanH >= 6
        ? { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }
        : { hour: '2-digit', minute: '2-digit', second: '2-digit' };
    const rows = new Map<string, DataPoint>();
    for (const series of historyData) {
      if (series.error || !series.points.length) continue;
      const min = Math.min(...series.points.map((p) => p.min));
      const max = Math.max(...series.points.map((p) => p.max));
      const base = series.engMin != null && series.engMax != null ? series.engMin : min;
      const range = series.engMin != null && series.engMax != null ? series.engMax - series.engMin || 1 : max - min || 1;
      for (const p of series.points) {
        let row = rows.get(p.t);
        if (!row) {
          row = { timestamp: new Date(p.t).toLocaleTimeString([], bucketFmt), epoch: Date.parse(p.t) };
          rows.set(p.t, row);
        }
        row[series.tagId] = Number(p.avg.toFixed(4));
        row[`${series.tagId}_norm`] = Number(Math.min(100, Math.max(0, ((p.avg - base) / range) * 100)).toFixed(1));
      }
    }
    return [...rows.values()].sort((a, b) => a.epoch - b.epoch);
  }, [historyData, windowSpanH]);

  const tagStatistics: TagStat[] = useMemo(() => {
    if (!historyData) return [];
    return activeTags.flatMap((tag) => {
      const series = historyData.find((s) => s.tagId === tag.id);
      if (!series || series.error || !series.stats) return [];
      const st = series.stats;
      const latest = liveValues[tag.id];
      const hasHistory = (st.count ?? 0) > 0 && st.min != null && st.max != null;
      const latestNumeric =
        typeof latest?.value === 'number'
          ? latest.value
          : typeof latest?.value === 'boolean'
            ? latest.value
              ? 1
              : 0
            : undefined;
      const hasCurrent = latestNumeric !== undefined || series.points.length > 0;
      const current = latestNumeric ?? series.points[series.points.length - 1]?.avg ?? 0;
      const meta = gatewayTags.find((tg) => tg.id === tag.id);
      let outOfRange: string | undefined;
      if (meta?.engMin != null && meta?.engMax != null && hasHistory) {
        if (st.min! < meta.engMin || st.max! > meta.engMax) outOfRange = `[${meta.engMin}, ${meta.engMax}]`;
      }
      return [
        {
          tagId: tag.id,
          name: series.name ?? tag.name,
          unit: series.unit ?? tag.unit,
          isBool: (series.dataType ?? tag.dataType) === 'Bool',
          color: tag.color,
          min: hasHistory ? Number((st.min ?? 0).toFixed(2)) : NaN,
          max: hasHistory ? Number((st.max ?? 0).toFixed(2)) : NaN,
          avg: hasHistory && st.avg != null ? Number(st.avg.toFixed(2)) : NaN,
          current: hasCurrent ? Number(Number(current).toFixed(2)) : NaN,
          stdDev: hasHistory && st.stdDev != null ? Number(st.stdDev.toFixed(2)) : NaN,
          count: st.count,
          quality: latest?.quality ?? (hasHistory ? 'Good' : 'NoData'),
          outOfRange,
        },
      ];
    });
  }, [activeTags, historyData, liveValues, gatewayTags]);

  const outOfRangeTags = useMemo(() => tagStatistics.filter((s) => s.outOfRange), [tagStatistics]);
  const quickChannels = useMemo(() => channels.filter((c) => c !== 'All').slice(0, 2), [channels]);

  const handleSelectQuickGroup = (type: 'all' | 'clear' | `ch:${string}`) => {
    if (type === 'all') {
      setSelectedTagIds(gatewayTags.slice(0, 6).map((tg) => tg.id));
      toast(t('hist.toast.top6'));
    } else if (type.startsWith('ch:')) {
      const chId = type.slice(3);
      const ids = gatewayTags.filter((tg) => tg.channelId === chId).slice(0, 8).map((tg) => tg.id);
      if (ids.length > 0) {
        setSelectedTagIds(ids);
        toast(`${chLabel(chId)} (${ids.length})`);
      }
    } else {
      setSelectedTagIds(gatewayTags.length ? [gatewayTags[0].id] : []);
      toast(t('hist.toast.reset'));
    }
  };

  const [presets, setPresets] = useState<HistPreset[]>(() => {
    try {
      const raw = JSON.parse(localStorage.getItem(PRESETS_KEY) ?? '[]') as HistPreset[];
      return Array.isArray(raw) ? raw.filter((p) => p?.name && Array.isArray(p.tagIds)) : [];
    } catch {
      return [];
    }
  });

  const persistPresets = (next: HistPreset[]): void => {
    setPresets(next);
    localStorage.setItem(PRESETS_KEY, JSON.stringify(next));
  };

  const savePreset = async (): Promise<void> => {
    if (!selectedTagIds.length) {
      toast(t('hist.preset.empty'));
      return;
    }
    const input = await promptDialog({
      title: t('hist.preset.promptName'),
      defaultValue: `${t('hist.preset.defaultName')} ${presets.length + 1}`,
    });
    const trimmed = input?.trim();
    if (!trimmed) return;
    const next = [...presets.filter((p) => p.name !== trimmed), { name: trimmed, tagIds: [...selectedTagIds] }].slice(-8);
    persistPresets(next);
    toast(t('hist.preset.saved', { name: trimmed }));
  };

  const applyPreset = (p: HistPreset): void => {
    const valid = p.tagIds.filter((id) => gatewayTags.some((tg) => tg.id === id)).slice(0, 8);
    if (!valid.length) {
      toast(t('hist.preset.stale', { name: p.name }));
      return;
    }
    setSelectedTagIds(valid);
    toast(t('hist.preset.applied', { name: p.name }));
  };

  const removePreset = (name: string): void => {
    persistPresets(presets.filter((p) => p.name !== name));
  };

  const handleExportPNG = () => {
    setIsExporting(true);
    try {
      const container = chartContainerRef.current;
      const svgElement = container?.querySelector('svg');
      if (!svgElement) {
        toast(t('hist.export.noSvg'), false);
        setIsExporting(false);
        return;
      }
      const serializer = new XMLSerializer();
      let svgString = serializer.serializeToString(svgElement);
      if (!svgString.match(/^<svg[^>]+xmlns="http:\/\/www\.w3\.org\/2000\/svg"/)) {
        svgString = svgString.replace(/^<svg/, '<svg xmlns="http://www.w3.org/2000/svg"');
      }
      const svgBlob = new Blob([svgString], { type: 'image/svg+xml;charset=utf-8' });
      const blobURL = URL.createObjectURL(svgBlob);
      const image = new window.Image();
      image.onload = () => {
        const canvas = document.createElement('canvas');
        const padding = 40;
        const headerHeight = 90;
        const colWidth = 340;
        const chartWidth = svgElement.clientWidth * 2;
        const cols = Math.max(1, Math.floor(chartWidth / colWidth));
        const footerRows = Math.max(1, Math.ceil(tagStatistics.length / cols));
        const footerHeight = 46 + footerRows * 26;
        canvas.width = chartWidth + padding * 2;
        canvas.height = svgElement.clientHeight * 2 + headerHeight + footerHeight;
        const ctx = canvas.getContext('2d');
        if (!ctx) return;

        ctx.fillStyle = isDark ? '#0f172a' : '#ffffff';
        ctx.fillRect(0, 0, canvas.width, canvas.height);
        ctx.fillStyle = isDark ? '#f8fafc' : '#0f172a';
        ctx.font = 'bold 28px sans-serif';
        ctx.fillText(t('hist.export.pngTitle'), padding, 45);
        ctx.fillStyle = isDark ? '#94a3b8' : '#64748b';
        ctx.font = '16px sans-serif';
        const dateStr = new Date().toLocaleString();
        const timeRangeStr =
          timePreset === 'custom' ? `${customStartDate} ~ ${customEndDate}` : t('hist.export.preset', { p: timePreset.toUpperCase() });
        const tagNames = activeTags.map((tag) => tag.name).join(', ');
        ctx.fillText(t('hist.export.meta', { range: timeRangeStr, time: dateStr, tags: tagNames }), padding, 75);
        ctx.strokeStyle = isDark ? '#1e293b' : '#e2e8f0';
        ctx.lineWidth = 2;
        ctx.beginPath();
        ctx.moveTo(padding, 88);
        ctx.lineTo(canvas.width - padding, 88);
        ctx.stroke();
        ctx.drawImage(image, padding, headerHeight, chartWidth, svgElement.clientHeight * 2);

        const footerY = headerHeight + svgElement.clientHeight * 2 + 30;
        ctx.beginPath();
        ctx.moveTo(padding, footerY - 15);
        ctx.lineTo(canvas.width - padding, footerY - 15);
        ctx.stroke();

        ctx.font = '14px monospace';
        tagStatistics.forEach((stat, idx) => {
          const col = idx % cols;
          const row = Math.floor(idx / cols);
          const x = padding + col * colWidth;
          const y = footerY + row * 26;
          ctx.fillStyle = stat.color;
          ctx.fillRect(x, y, 12, 12);
          ctx.fillStyle = isDark ? '#e2e8f0' : '#334155';
          const avgTxt = Number.isNaN(stat.avg) ? '—' : `${stat.avg}${stat.unit}`;
          const minTxt = Number.isNaN(stat.min) ? '—' : String(stat.min);
          const maxTxt = Number.isNaN(stat.max) ? '—' : String(stat.max);
          ctx.fillText(`${stat.name}: Avg ${avgTxt} (Min ${minTxt}, Max ${maxTxt})`, x + 18, y + 11);
        });

        const pngURL = canvas.toDataURL('image/png');
        const downloadLink = document.createElement('a');
        downloadLink.download = `Historian_Trend_${Date.now()}.png`;
        downloadLink.href = pngURL;
        document.body.appendChild(downloadLink);
        downloadLink.click();
        document.body.removeChild(downloadLink);
        URL.revokeObjectURL(blobURL);
        toast(t('hist.export.pngDone'));
        setIsExporting(false);
      };
      image.src = blobURL;
    } catch {
      toast(t('hist.export.pngFail'), false);
      setIsExporting(false);
    }
  };

  const handleExportCSV = () => {
    const headers = ['Timestamp', 'Epoch_ms', ...activeTags.map((tg) => escapeCsvCell(`${tg.name} (${tg.unit || 'value'})`))];
    const rows = chartData.map((row) => [
      escapeCsvCell(row.timestamp),
      escapeCsvCell(row.epoch),
      ...activeTags.map((tg) => escapeCsvCell(row[tg.id])),
    ].join(','));
    downloadBlobCsv(`Historian_Data_${Date.now()}.csv`, [headers.join(','), ...rows].join('\r\n'));
    toast(t('hist.export.csvDone', { n: chartData.length }));
  };

  const handleExportSVG = () => {
    const svgElement = chartContainerRef.current?.querySelector('svg');
    if (!svgElement) return;
    const svgString = new XMLSerializer().serializeToString(svgElement);
    const blob = new Blob([svgString], { type: 'image/svg+xml;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = `Historian_Vector_${Date.now()}.svg`;
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
    URL.revokeObjectURL(url);
    toast(t('hist.export.svgDone'));
  };

  return (
    <div className="space-y-6">
      {/* TOP CONTROL BAR */}
      <div className="bg-white dark:bg-slate-900 rounded-xl border border-slate-200 dark:border-slate-800 shadow-sm p-4 md:p-5 space-y-4">
        <div className="flex flex-col lg:flex-row items-start lg:items-center justify-between gap-4 pb-4 border-b border-slate-100 dark:border-slate-800">
          <div className="flex flex-wrap items-center gap-1.5">
            <div className="flex items-center gap-1.5 text-xs font-bold text-slate-700 dark:text-slate-200 mr-2">
              <Clock className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
              <span>{t('hist.toolbar.timeWindow')}</span>
            </div>
            {(['15m', '1h', '6h', '24h', '7d', '30d', 'custom'] as TimePreset[]).map((preset) => (
              <button
                key={preset}
                type="button"
                onClick={() => setTimePreset(preset)}
                className={`px-3 py-1.5 rounded-lg text-xs font-bold transition-all ${
                  timePreset === preset
                    ? 'bg-indigo-600 text-white shadow-sm shadow-indigo-600/30'
                    : 'bg-slate-100 dark:bg-slate-800 hover:bg-slate-200 dark:hover:bg-slate-700 text-slate-600 dark:text-slate-300'
                }`}
              >
                {preset === 'custom' ? t('hist.toolbar.customRange') : preset.toUpperCase()}
              </button>
            ))}

            <button
              type="button"
              onClick={() => setIsAutoRefresh(!isAutoRefresh)}
              className={`ml-1 px-3 py-1.5 rounded-lg text-xs font-bold border flex items-center gap-1.5 transition-all ${
                isAutoRefresh
                  ? 'bg-emerald-50 dark:bg-emerald-500/15 text-emerald-700 dark:text-emerald-300 border-emerald-300 dark:border-emerald-500/40'
                  : 'bg-slate-50 dark:bg-slate-800 hover:bg-slate-100 dark:hover:bg-slate-700 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700'
              }`}
            >
              <RefreshCw className={`w-3.5 h-3.5 ${isAutoRefresh ? 'animate-spin' : ''}`} />
              {isAutoRefresh ? t('hist.toolbar.livePolling') : t('hist.toolbar.paused')}
            </button>
          </div>

          <div className="flex items-center gap-2 flex-wrap">
            {readableSinks.length > 0 && (
              <div className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-xs">
                <Database className="w-3.5 h-3.5 text-indigo-500 shrink-0" />
                <span className="text-slate-500 dark:text-slate-400 font-medium">{t('hist.sourceLabel')}</span>
                <select
                  aria-label={t('hist.sourceLabel')}
                  value={selectedSinkId}
                  onChange={(e) => setSelectedSinkId(e.target.value)}
                  className="bg-transparent font-semibold text-slate-700 dark:text-slate-200 focus:outline-none cursor-pointer"
                >
                  <option value="">
                    {activeSourceId
                      ? t('hist.defaultSuffix', { name: readableSinks.find((s) => s.id === activeSourceId)?.name ?? activeSourceId })
                      : t('hist.defaultSource')}
                  </option>
                  {readableSinks.map((sk) => (
                    <option key={sk.id} value={sk.id}>
                      {sk.name} ({sk.driver})
                    </option>
                  ))}
                </select>
              </div>
            )}
            <button
              type="button"
              onClick={handleExportPNG}
              disabled={isExporting}
              className="px-3.5 py-1.5 bg-indigo-600 hover:bg-indigo-700 text-white text-xs font-bold rounded-lg shadow-sm transition-all flex items-center gap-1.5 whitespace-nowrap"
            >
              <Image className="w-3.5 h-3.5" />
              <span>{isExporting ? t('hist.toolbar.generatingPng') : t('hist.toolbar.exportPng')}</span>
            </button>
            <button
              type="button"
              onClick={handleExportSVG}
              className="px-3 py-1.5 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-700 text-slate-700 dark:text-slate-200 text-xs font-bold rounded-lg shadow-sm transition-all flex items-center gap-1.5 whitespace-nowrap"
              title={t('hist.toolbar.svgTitle')}
            >
              <Sparkles className="w-3.5 h-3.5 text-indigo-500" />
              <span>SVG</span>
            </button>
            <button
              type="button"
              onClick={handleExportCSV}
              className="px-3 py-1.5 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-700 text-slate-700 dark:text-slate-200 text-xs font-bold rounded-lg shadow-sm transition-all flex items-center gap-1.5 whitespace-nowrap"
            >
              <FileSpreadsheet className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400" />
              <span>{t('hist.toolbar.exportCsv')}</span>
            </button>
          </div>
        </div>

        {timePreset === 'custom' && (
          <div className="p-3.5 bg-indigo-50/50 dark:bg-indigo-500/10 rounded-xl border border-indigo-100 dark:border-indigo-500/30 flex flex-wrap items-center gap-4 text-xs">
            <div className="flex items-center gap-2">
              <Calendar className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
              <label htmlFor="hist-start" className="font-bold text-slate-700 dark:text-slate-200">{t('hist.toolbar.startTime')}</label>
              <input
                id="hist-start"
                type="datetime-local"
                value={customStartDate}
                onChange={(e) => setCustomStartDate(e.target.value)}
                className="px-2.5 py-1 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md font-mono text-slate-700 dark:text-slate-100"
              />
            </div>
            <div className="flex items-center gap-2">
              <label htmlFor="hist-end" className="font-bold text-slate-700 dark:text-slate-200">{t('hist.toolbar.endTime')}</label>
              <input
                id="hist-end"
                type="datetime-local"
                value={customEndDate}
                onChange={(e) => setCustomEndDate(e.target.value)}
                className="px-2.5 py-1 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md font-mono text-slate-700 dark:text-slate-100"
              />
            </div>
            <div className="flex items-center gap-2">
              <label htmlFor="hist-resample" className="font-bold text-slate-700 dark:text-slate-200">{t('hist.toolbar.resample')}</label>
              <select
                id="hist-resample"
                value={samplingInterval}
                onChange={(e) => setSamplingInterval(e.target.value as '1s' | '5s' | '1m' | '5m')}
                className="px-2 py-1 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md text-slate-700 dark:text-slate-100 font-semibold"
              >
                <option value="1s">{t('hist.toolbar.resample1s')}</option>
                <option value="5s">{t('hist.toolbar.resample5s')}</option>
                <option value="1m">{t('hist.toolbar.resample1m')}</option>
                <option value="5m">{t('hist.toolbar.resample5m')}</option>
              </select>
            </div>
            <button
              type="button"
              onClick={() => {
                setRefreshTrigger((prev) => prev + 1);
                toast(t('hist.toast.rangeApplied'));
              }}
              className="px-3 py-1 bg-indigo-600 text-white font-bold rounded-md hover:bg-indigo-700"
            >
              {t('hist.toolbar.applyRange')}
            </button>
          </div>
        )}

        <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 pt-1">
          <div className="flex items-center gap-2 flex-wrap text-xs">
            <span className="font-bold text-slate-500 dark:text-slate-400">{t('hist.quick.title')}</span>
            <button
              type="button"
              onClick={() => handleSelectQuickGroup('all')}
              className="px-2.5 py-1 bg-slate-100 dark:bg-slate-800 hover:bg-slate-200 dark:hover:bg-slate-700 text-slate-700 dark:text-slate-200 rounded font-medium"
            >
              {t('hist.quick.top6')}
            </button>
            {quickChannels.map((chId) => (
              <button
                key={chId}
                type="button"
                onClick={() => handleSelectQuickGroup(`ch:${chId}`)}
                className="px-2.5 py-1 bg-slate-100 dark:bg-slate-800 hover:bg-slate-200 dark:hover:bg-slate-700 text-slate-700 dark:text-slate-200 rounded font-medium"
                title={chId}
              >
                {chLabel(chId)}
              </button>
            ))}
            <button
              type="button"
              onClick={() => handleSelectQuickGroup('clear')}
              className="px-2.5 py-1 text-rose-600 dark:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-500/15 rounded font-medium"
            >
              {t('hist.quick.reset')}
            </button>
            <span className="w-px h-4 bg-slate-200 dark:bg-slate-700 mx-0.5" />
            <button
              type="button"
              onClick={() => void savePreset()}
              className="px-2.5 py-1 bg-indigo-50 dark:bg-indigo-500/15 hover:bg-indigo-100 dark:hover:bg-indigo-500/25 text-indigo-700 dark:text-indigo-300 rounded font-medium flex items-center gap-1"
              title={t('hist.preset.saveTitle')}
            >
              <Check className="w-3 h-3" /> {t('hist.preset.saveBtn')}
            </button>
            {presets.map((p) => (
              <span
                key={p.name}
                className="inline-flex items-center bg-white dark:bg-slate-800 border border-indigo-200 dark:border-indigo-500/40 text-indigo-700 dark:text-indigo-300 rounded overflow-hidden"
              >
                <button
                  type="button"
                  onClick={() => applyPreset(p)}
                  className="px-2 py-1 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 font-medium max-w-[140px] truncate"
                  title={t('hist.preset.applyTitle', { n: p.tagIds.length })}
                >
                  {p.name}
                </button>
                <button
                  type="button"
                  onClick={() => removePreset(p.name)}
                  className="px-1 py-1.5 hover:bg-indigo-100 dark:hover:bg-indigo-500/25 text-indigo-400"
                  title={t('hist.preset.remove')}
                  aria-label={`${t('hist.preset.remove')} ${p.name}`}
                >
                  <X className="w-3 h-3" />
                </button>
              </span>
            ))}
          </div>

          <div className="flex items-center gap-2 text-xs flex-wrap">
            <div className="flex items-center bg-slate-100 dark:bg-slate-800 p-0.5 rounded-lg border border-slate-200 dark:border-slate-700">
              <button
                type="button"
                onClick={() => setScalingMode('raw')}
                className={`px-2.5 py-1 rounded font-bold transition-all ${
                  scalingMode === 'raw' ? 'bg-white dark:bg-slate-900 text-indigo-600 dark:text-indigo-400 shadow-xs' : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                }`}
                title={t('hist.scaling.rawTitle')}
              >
                {t('hist.scaling.raw')}
              </button>
              <button
                type="button"
                onClick={() => setScalingMode('normalized')}
                className={`px-2.5 py-1 rounded font-bold transition-all ${
                  scalingMode === 'normalized' ? 'bg-white dark:bg-slate-900 text-indigo-600 dark:text-indigo-400 shadow-xs' : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                }`}
                title={t('hist.scaling.normTitle')}
              >
                {t('hist.scaling.norm')}
              </button>
            </div>

            <select
              aria-label="Curve style"
              value={curveType}
              onChange={(e) => setCurveType(e.target.value as CurveType)}
              className="px-2.5 py-1 bg-slate-50 dark:bg-slate-800 border border-slate-200 dark:border-slate-700 rounded-lg text-slate-700 dark:text-slate-200 font-semibold focus:outline-none"
            >
              <option value="monotone">{t('hist.curve.spline')}</option>
              <option value="linear">{t('hist.curve.linear')}</option>
              <option value="step">{t('hist.curve.step')}</option>
            </select>

            <button
              type="button"
              onClick={() => setShowAreaGradient(!showAreaGradient)}
              className={`p-1.5 rounded-lg border transition-all ${
                showAreaGradient
                  ? 'bg-indigo-50 dark:bg-indigo-500/15 border-indigo-200 dark:border-indigo-500/40 text-indigo-600 dark:text-indigo-400'
                  : 'bg-slate-50 dark:bg-slate-800 border-slate-200 dark:border-slate-700 text-slate-500 dark:text-slate-400'
              }`}
              title={t('hist.display.areaGradient')}
              aria-label={t('hist.display.areaGradient')}
            >
              <Layers className="w-3.5 h-3.5" />
            </button>
            <button
              type="button"
              onClick={() => setShowGrid(!showGrid)}
              className={`p-1.5 rounded-lg border transition-all ${
                showGrid
                  ? 'bg-indigo-50 dark:bg-indigo-500/15 border-indigo-200 dark:border-indigo-500/40 text-indigo-600 dark:text-indigo-400'
                  : 'bg-slate-50 dark:bg-slate-800 border-slate-200 dark:border-slate-700 text-slate-500 dark:text-slate-400'
              }`}
              title={t('hist.display.grid')}
              aria-label={t('hist.display.grid')}
            >
              <Sliders className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>
      </div>

      {/* MAIN CONTENT */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6">
        <TagPickerSidebar
          totalTags={gatewayTags.length}
          selectedTagIds={selectedTagIds}
          activeTags={activeTags}
          searchQuery={searchQuery}
          onSearchChange={setSearchQuery}
          channels={channels}
          selectedChannelFilter={selectedChannelFilter}
          onChannelFilterChange={setSelectedChannelFilter}
          chLabel={chLabel}
          filteredCount={filteredAvailableTags.length}
          pagedTags={pagedTags}
          liveValues={liveValues}
          tagVisibility={tagVisibility}
          onToggleTag={handleToggleTag}
          onToggleVisibility={handleToggleVisibility}
          page={safeTagPage}
          totalPages={tagTotalPages}
          onPageChange={setTagPage}
        />

        <TrendChart
          chartContainerRef={chartContainerRef}
          chartData={chartData}
          activeTags={activeTags}
          tagVisibility={tagVisibility}
          onToggleVisibility={handleToggleVisibility}
          scalingMode={scalingMode}
          curveType={curveType}
          showAreaGradient={showAreaGradient}
          showGrid={showGrid}
          showDataPoints={false}
          isLoading={isLoading}
          hasHistoryResponse={Boolean(historyData)}
          dataError={dataError}
          outOfRangeTags={outOfRangeTags}
        />
      </div>

      <EnvelopeStatsTable
        tagStatistics={tagStatistics}
        activeTags={activeTags}
        chLabel={chLabel}
        timePreset={timePreset}
        bucketLabel={historyData?.[0]?.intervalSec ? `${historyData[0].intervalSec}s` : t('hist.stats.bucketAuto')}
        pointCount={chartData.length}
      />
    </div>
  );
}
