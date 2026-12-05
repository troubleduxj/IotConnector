import React from 'react';
import type { CapturedFrame } from '../../api';
import { useI18n } from '../../i18n';
import { ROLE_MIN_HINT } from '../../auth';

export interface ChannelFramesTabProps {
  channelName: string;
  protocol?: string;
  frames: CapturedFrame[];
  framesPaused: boolean;
  onTogglePause: () => void;
  onClearFrames: () => void;
  readOnly: boolean;
  canOperator: boolean;
}

function decodeHexUtf8(hexStr: string): string {
  const clean = hexStr.trim();
  if (!clean || clean.length % 2 !== 0) return '';
  try {
    const bytes = new Uint8Array(clean.length / 2);
    for (let i = 0; i < clean.length; i += 2) {
      bytes[i / 2] = parseInt(clean.slice(i, i + 2), 16);
    }
    return new TextDecoder('utf-8', { fatal: false }).decode(bytes);
  } catch {
    return '';
  }
}

export default function ChannelFramesTab({
  channelName,
  protocol,
  frames,
  framesPaused,
  onTogglePause,
  onClearFrames,
  readOnly,
  canOperator,
}: ChannelFramesTabProps): React.JSX.Element {
  const { t } = useI18n();
  const isSqlRdb = protocol === 'SQL / RDB';
  const isHttpRest = protocol === 'HTTP / REST API';
  const isOpcua = protocol === 'OPC UA';
  const isPlaintextMode = isSqlRdb || isHttpRest || isOpcua;

  return (
    <div className="p-4 md:p-6">
      <div className="flex flex-wrap items-center justify-between gap-2 mb-3">
        <p className="text-xs text-slate-600 dark:text-slate-400">{t('dev.diag.captureHint', { name: channelName })}</p>
        <div className="flex items-center gap-2 shrink-0">
          <button
            type="button"
            onClick={onTogglePause}
            className={`px-2.5 py-1 text-xs font-bold rounded-md border ${
              framesPaused
                ? 'bg-slate-100 text-slate-600 border-slate-200 dark:bg-slate-800 dark:text-slate-300 dark:border-slate-700'
                : 'bg-emerald-50 text-emerald-700 border-emerald-300 dark:bg-emerald-500/15 dark:text-emerald-300 dark:border-emerald-500/40'
            }`}
          >
            {framesPaused ? t('dev.diag.paused') : t('dev.diag.live')}
          </button>
          <button
            type="button"
            onClick={onClearFrames}
            disabled={readOnly || !canOperator}
            title={!canOperator ? ROLE_MIN_HINT.operator : undefined}
            className="px-2.5 py-1 text-xs font-bold text-slate-600 dark:text-slate-300 bg-white dark:bg-slate-800 border border-slate-300 dark:border-slate-700 rounded-md hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {t('dev.diag.clear')}
          </button>
        </div>
      </div>

      {/* 规范 §5.7 深色技术面板 */}
      <div className="rounded-xl bg-slate-900 border border-slate-700 shadow-inner overflow-hidden">
        <div className="bg-slate-800 border-b border-slate-700 px-4 py-2 flex items-center justify-between">
          <div className="flex items-center gap-2">
            <span className="w-2.5 h-2.5 rounded-full bg-rose-500/80" />
            <span className="w-2.5 h-2.5 rounded-full bg-amber-500/80" />
            <span className="w-2.5 h-2.5 rounded-full bg-emerald-500/80" />
            <span className="ml-2 text-xs font-mono text-slate-300">
              {channelName} · {isSqlRdb ? t('dev.diag.sqlWireMode') : isHttpRest ? t('dev.diag.httpWireMode') : isOpcua ? t('dev.diag.opcuaWireMode') : 'TCP Wire Capture'}
            </span>
          </div>
          {!framesPaused && (
            <span className="inline-flex items-center gap-1.5 text-[11px] font-mono font-bold text-emerald-400">
              <span className="w-1.5 h-1.5 rounded-full bg-emerald-400 animate-pulse" />
              LIVE
            </span>
          )}
        </div>
        <div className="p-4 min-h-[320px] max-h-[420px] overflow-y-auto font-mono text-[11px] leading-5">
          {frames.length === 0 ? (
            <div className="text-slate-400">{t('dev.diag.waiting')}</div>
          ) : (
            frames.map((f, i) => {
              const decodedText = isPlaintextMode ? decodeHexUtf8(f.hex) : '';
              const isErr = isPlaintextMode && /^(ERR:|WRITE ERR:|HTTP [45]\d\d)/i.test(decodedText || f.note || '');
              return (
                <div key={i} className="py-1.5 border-b border-slate-800/80">
                  <div className="flex items-center gap-2">
                    <span className="text-slate-400 tabular-nums shrink-0">{new Date(f.ts).toLocaleTimeString()}</span>
                    <span
                      className={`shrink-0 px-1.5 py-0.2 rounded font-bold ${
                        f.dir === 'TX' ? 'bg-amber-500/15 text-amber-400' : isErr ? 'bg-rose-500/20 text-rose-400' : 'bg-emerald-500/15 text-emerald-400'
                      }`}
                    >
                      {f.dir}
                    </span>
                    <span className="text-slate-400 tabular-nums shrink-0">{f.bytes}B</span>
                    {f.note && <span className="text-indigo-300 font-semibold truncate" title={f.note}>{f.note}</span>}
                  </div>
                  {isPlaintextMode && decodedText ? (
                    <div className={`break-all whitespace-pre-wrap mt-1 ${isErr ? 'text-rose-300' : f.dir === 'TX' ? 'text-cyan-300' : 'text-emerald-300'}`}>
                      {decodedText}
                    </div>
                  ) : (
                    <div className="text-cyan-300 break-all mt-0.5">{f.hex}</div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </div>
    </div>
  );
}
