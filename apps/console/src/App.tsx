/**
 * @license
 * SPDX-License-Identifier: Apache-2.0
 */

import React, { Component, Suspense, useEffect, useState } from 'react';
import {
  LayoutDashboard, Activity, FileSpreadsheet, LineChart, Code, Server, Settings, Database, Timer, Layers,
  Menu, X, Bell, LogOut, Languages, Loader2, AlertTriangle, RotateCcw, Moon, Sun,
} from 'lucide-react';
// 视图懒加载分包（PRD §12 工程整改）：首屏只打入口包，各视图按需加载
const Dashboard = React.lazy(() => import('./views/Dashboard'));
const DeviceManagement = React.lazy(() => import('./views/DeviceManagement'));
const Diagnostics = React.lazy(() => import('./views/Diagnostics'));
const Recipes = React.lazy(() => import('./views/Recipes'));
const Historian = React.lazy(() => import('./views/Historian'));
const Scripts = React.lazy(() => import('./views/Scripts'));
const SystemConfiguration = React.lazy(() => import('./views/SystemConfiguration'));
const DataStorage = React.lazy(() => import('./views/DataStorage'));
const DatabaseManager = React.lazy(() => import('./views/databases/DatabaseManager'));
const AcquisitionScheduler = React.lazy(() => import('./views/AcquisitionScheduler'));
const AlarmCenter = React.lazy(() => import('./views/AlarmCenter'));
import Login from './views/Login';
import ForceChangePassword from './views/ForceChangePassword';
import { fetchMe, fetchSystemInfo, logout, type ConsoleUser } from './api';
import { AUTH_EXPIRED_EVENT } from './api';
import { useRuntime } from './store/runtime';
import { I18nProvider, useI18n } from './i18n';
import { ThemeProvider, useTheme } from './theme';
import { AuthProvider } from './auth';
import { Toaster } from './components/Toast';
import { DialogHost } from './components/confirm';

type View = 'dashboard' | 'devices' | 'scheduler' | 'databases' | 'storage' | 'diagnostics' | 'recipes' | 'historian' | 'alarms' | 'scripts' | 'settings';

const VALID_VIEWS: View[] = ['dashboard', 'devices', 'scheduler', 'databases', 'storage', 'diagnostics', 'recipes', 'historian', 'alarms', 'scripts', 'settings'];

/** hash 路由（#/alarms 深链）：刷新/分享链接直达对应视图 */
function viewFromHash(): View {
  const h = window.location.hash.replace(/^#\/?/, '').split('?')[0];
  if (h === 'devices' || h.startsWith('devices/')) return 'devices';
  return (VALID_VIEWS as string[]).includes(h) ? (h as View) : 'dashboard';
}

function deviceRouteFromHash(): { id: string; mode: 'view' | 'edit' } | null {
  const match = window.location.hash.match(/^#\/devices\/([^?]+)(?:\?mode=(view|edit))?$/);
  if (!match) return null;
  return { id: decodeURIComponent(match[1]), mode: match[2] === 'edit' ? 'edit' : 'view' };
}

const ROLE_KEYS: Record<string, string> = { admin: 'role.admin', engineer: 'role.engineer', operator: 'role.operator', viewer: 'role.viewer' };

export default function App(): React.JSX.Element {
  return (
    <ThemeProvider>
      <I18nProvider>
        <Shell />
      </I18nProvider>
    </ThemeProvider>
  );
}

/** 认证门卫：会话有效进主界面，否则登录页 */
function Shell(): React.JSX.Element {
  const [user, setUser] = useState<ConsoleUser | 'loading'>('loading');
  const [mustChange, setMustChange] = useState(false);

  useEffect(() => {
    // me 携带 mustChangePassword：刷新/重开页面后仍恢复强制改密 gate
    fetchMe().then((u) => { setMustChange(Boolean(u?.mustChangePassword)); setUser(u); }).catch(() => setUser(null));
    const onExpired = (): void => {
      useRuntime.getState().disconnect();
      setUser(null);
    };
    window.addEventListener(AUTH_EXPIRED_EVENT, onExpired);
    return () => window.removeEventListener(AUTH_EXPIRED_EVENT, onExpired);
  }, []);

  if (user === 'loading') {
    return <div className="min-h-screen bg-slate-900" />;
  }
  if (user === null) {
    return <Login onLogin={(u, mc) => { setUser(u); setMustChange(Boolean(mc)); }} />;
  }
  if (mustChange) {
    return <ForceChangePassword onDone={() => setMustChange(false)} />;
  }
  return (
    <AuthProvider user={user}>
      <Console user={user} onLogout={() => setUser(null)} />
    </AuthProvider>
  );
}

function Console({ user, onLogout }: { user: ConsoleUser; onLogout: () => void }): React.JSX.Element {
  const { t, lang, setLang } = useI18n();
  const { isDark, toggle: toggleTheme } = useTheme();
  const [currentView, setCurrentViewState] = useState<View>(viewFromHash);
  const [, setCurrentHash] = useState(() => window.location.hash);
  const [isMobileMenuOpen, setIsMobileMenuOpen] = useState(false);

  useEffect(() => {
    useRuntime.getState().connect();
    return () => {
      useRuntime.getState().disconnect();
    };
  }, []);

  useEffect(() => {
    const onHash = (): void => {
      setCurrentHash(window.location.hash);
      setCurrentViewState(viewFromHash());
    };
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  }, []);

  const setCurrentView = (v: View): void => {
    window.location.hash = v === 'dashboard' ? '/' : `/${v}`;
    setCurrentViewState(v);
  };

  const navGroups: Array<{
    title: string;
    items: Array<{ id: View; name: string; icon: React.ComponentType<{ className?: string }> }>;
  }> = [
    {
      title: t('nav.group.realtime'),
      items: [
        { id: 'dashboard', name: t('nav.dashboard'), icon: LayoutDashboard },
        { id: 'devices', name: t('nav.devices'), icon: Server },
        { id: 'scheduler', name: t('nav.scheduler'), icon: Timer },
      ],
    },
    {
      title: t('nav.group.data'),
      items: [
        { id: 'databases', name: t('nav.databases'), icon: Database },
        { id: 'storage', name: t('nav.storage'), icon: Layers },
        { id: 'historian', name: t('nav.historian'), icon: LineChart },
      ],
    },
    {
      title: t('nav.group.control'),
      items: [
        { id: 'diagnostics', name: t('nav.diagnose'), icon: Activity },
        { id: 'recipes', name: t('nav.recipes'), icon: FileSpreadsheet },
        { id: 'alarms', name: t('nav.alarms'), icon: Bell },
        { id: 'scripts', name: t('nav.scripts'), icon: Code },
      ],
    },
    {
      title: t('nav.group.ops'),
      items: [
        { id: 'settings', name: t('nav.settings'), icon: Settings },
      ],
    },
  ];
  const navigation = navGroups.flatMap((g) => g.items);

  const doLogout = async (): Promise<void> => {
    useRuntime.getState().disconnect();
    await logout();
    onLogout();
  };

  const renderView = (): React.JSX.Element => {
    switch (currentView) {
      case 'dashboard':
        return <Dashboard onNavigate={(v) => setCurrentView(v)} />;
      case 'devices':
        {const route = deviceRouteFromHash();
        return <DeviceManagement key={route ? `${route.id}:${route.mode}` : 'device-list'} userRole={user.role} standalone={Boolean(route)} routeId={route?.id} routeMode={route?.mode} onBack={() => setCurrentView('devices')} />;}
      case 'scheduler':
        return <AcquisitionScheduler />;
      case 'databases':
        return <DatabaseManager />;
      case 'storage':
        return <DataStorage />;
      case 'diagnostics':
        return <Diagnostics />;
      case 'recipes':
        return <Recipes />;
      case 'historian':
        return <Historian />;
      case 'alarms':
        return <AlarmCenter />;
      case 'scripts':
        return <Scripts />;
      case 'settings':
        return <SystemConfiguration onNavigate={(v) => setCurrentView(v as View)} />;
      default:
        return <Dashboard />;
    }
  };

  return (
    <div className="min-h-screen bg-[#F8FAFC] dark:bg-slate-950 flex font-sans text-slate-900 dark:text-slate-100 overflow-hidden relative">
      <Toaster />
      <DialogHost />
      {/* Mobile Overlay */}
      {isMobileMenuOpen && (
        <div
          className="fixed inset-0 bg-slate-900/50 z-40 md:hidden backdrop-blur-sm"
          onClick={() => setIsMobileMenuOpen(false)}
        />
      )}

      {/* Sidebar */}
      <aside className={`fixed inset-y-0 left-0 z-50 w-64 bg-slate-900 dark:bg-slate-950 dark:border-r dark:border-slate-800 flex flex-col shrink-0 transform transition-transform duration-300 md:relative md:translate-x-0 ${isMobileMenuOpen ? 'translate-x-0' : '-translate-x-full'}`}>
        <div className="p-6 border-b border-slate-800 flex items-center justify-between">
          <div className="flex items-center gap-3">
            <div className="w-8 h-8 bg-indigo-500 rounded flex items-center justify-center shrink-0">
              <Activity className="w-5 h-5 text-white" />
            </div>
            <span className="font-bold text-white text-lg tracking-tight">FactoryBridge</span>
          </div>
          <button
            type="button"
            aria-label={t('header.closeMenu')}
            className="md:hidden text-slate-400 hover:text-white p-1 rounded"
            onClick={() => setIsMobileMenuOpen(false)}
          >
            <X className="w-5 h-5" />
          </button>
        </div>
        <nav aria-label={t('nav.group')} className="flex-1 overflow-y-auto py-4 px-3 space-y-5 fb-scroll-subtle">
          {navGroups.map((group) => (
            <div key={group.title} className="space-y-1">
              <div className="text-[11px] font-semibold text-slate-500 tracking-wider px-3 mb-1.5">{group.title}</div>
              {group.items.map((item) => {
                const Icon = item.icon;
                const isActive = currentView === item.id;
                return (
                  <button
                    key={item.id}
                    type="button"
                    aria-current={isActive ? 'page' : undefined}
                    onClick={() => {
                      setCurrentView(item.id);
                      setIsMobileMenuOpen(false);
                    }}
                    className={`w-full flex items-center gap-3 px-3 py-2 rounded-md transition-colors text-left ${
                      isActive
                        ? 'bg-indigo-600 text-white shadow-sm'
                        : 'text-slate-300 hover:bg-slate-800 hover:text-white'
                    }`}
                  >
                    <Icon className="w-4 h-4 shrink-0" />
                    <span className="font-medium text-sm">{item.name}</span>
                  </button>
                );
              })}
            </div>
          ))}
        </nav>
        <SidebarHealthCard />
      </aside>

      {/* Main Content */}
      <main className="flex-1 flex flex-col h-screen overflow-hidden min-w-0">
        <header className="h-16 bg-white dark:bg-slate-900 border-b border-slate-200 dark:border-slate-800 flex items-center justify-between px-4 md:px-8 shrink-0 z-10 gap-2">
          <div className="flex items-center gap-3 md:gap-4 min-w-0">
            <button
              type="button"
              aria-label={t('header.openMenu')}
              className="md:hidden p-2 -ml-2 text-slate-500 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 rounded-md"
              onClick={() => setIsMobileMenuOpen(true)}
            >
              <Menu className="w-5 h-5" />
            </button>
            <h1 className="text-base md:text-lg font-semibold text-slate-800 dark:text-slate-100 truncate">
              {navigation.find((item) => item.id === currentView)?.name}
            </h1>
            <GatewayStatusBadge />
          </div>
          <div className="flex items-center gap-2 sm:gap-3 shrink-0">
            <button
              type="button"
              onClick={toggleTheme}
              aria-label={isDark ? t('header.themeLight') : t('header.themeDark')}
              title={isDark ? t('header.themeLight') : t('header.themeDark')}
              className="flex items-center justify-center p-2 text-slate-600 dark:text-slate-300 hover:text-indigo-600 dark:hover:text-indigo-300 border border-slate-200 dark:border-slate-700 rounded-md hover:border-indigo-300 dark:hover:border-indigo-500/60 bg-white dark:bg-slate-800/70 transition-colors"
            >
              {isDark ? <Sun className="w-4 h-4 text-amber-400" /> : <Moon className="w-4 h-4" />}
            </button>
            <button
              type="button"
              onClick={() => setLang(lang === 'zh' ? 'en' : 'zh')}
              className="flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-bold text-slate-600 dark:text-slate-300 hover:text-indigo-600 dark:hover:text-indigo-300 border border-slate-200 dark:border-slate-700 rounded-md hover:border-indigo-300 dark:hover:border-indigo-500/60 bg-white dark:bg-slate-800/70 transition-colors"
              title={t('header.switchLang')}
              aria-label={t('header.switchLang')}
            >
              <Languages className="w-4 h-4" />
              {t('header.lang')}
            </button>
            <div className="flex items-center gap-2 pl-2 border-l border-slate-200 dark:border-slate-800">
              <div className="w-8 h-8 rounded-full bg-indigo-100 dark:bg-indigo-500/20 flex items-center justify-center text-indigo-700 dark:text-indigo-300 font-bold text-xs">
                {user.username.slice(0, 2).toUpperCase()}
              </div>
              <div className="hidden sm:block leading-tight">
                <div className="text-xs font-bold text-slate-800 dark:text-slate-100">{user.username}</div>
                <div className="text-[11px] text-slate-500 dark:text-slate-400">{user.role in ROLE_KEYS ? t(ROLE_KEYS[user.role]) : user.role}</div>
              </div>
              <button
                type="button"
                onClick={() => void doLogout()}
                className="p-2 text-slate-500 dark:text-slate-400 hover:text-rose-600 dark:hover:text-rose-300 hover:bg-rose-50 dark:hover:bg-rose-500/15 rounded-md transition-colors"
                title={t('header.logout')}
                aria-label={t('header.logout')}
              >
                <LogOut className="w-4 h-4" />
              </button>
            </div>
          </div>
        </header>
        <div className="flex-1 overflow-auto p-4 md:p-8">
          <div className="max-w-7xl mx-auto flex flex-col gap-6">
            <ViewErrorBoundary key={currentView} title={t('header.errorTitle')} retryLabel={t('header.errorRetry')}>
              <Suspense fallback={<ViewFallback />}>
                {renderView()}
              </Suspense>
            </ViewErrorBoundary>
          </div>
        </div>
      </main>
    </div>
  );
}

class ViewErrorBoundary extends Component<
  { children: React.ReactNode; title: string; retryLabel: string },
  { error: Error | null }
> {
  state: { error: Error | null } = { error: null };

  static getDerivedStateFromError(error: Error): { error: Error } {
    return { error };
  }

  render(): React.ReactNode {
    if (this.state.error) {
      return (
        <div className="bg-white rounded-xl border border-rose-200 shadow-sm p-8 text-center space-y-3">
          <AlertTriangle className="w-8 h-8 text-rose-500 mx-auto" />
          <div className="text-base font-bold text-slate-800">{this.props.title}</div>
          <div className="text-xs font-mono text-slate-500 break-all">{this.state.error.message}</div>
          <button
            onClick={() => this.setState({ error: null })}
            className="inline-flex items-center gap-1.5 px-4 py-2 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700"
          >
            <RotateCcw className="w-3.5 h-3.5" />
            {this.props.retryLabel}
          </button>
        </div>
      );
    }
    return this.props.children;
  }
}

/** 侧栏底部真实通道健康度与网关版本 */
function SidebarHealthCard(): React.JSX.Element {
  const channels = useRuntime((s) => s.channels);
  const { t } = useI18n();
  const [version, setVersion] = useState<string>('—');

  useEffect(() => {
    fetchSystemInfo()
      .then((info) => {
        if (info?.version) setVersion(info.version);
      })
      .catch(() => {});
  }, []);

  const list = Object.values(channels);
  const total = list.length;
  const online = list.filter((c) => c.state === 'online').length;
  const pct = total > 0 ? Math.round((online / total) * 100) : 0;
  const barCls = total === 0 ? 'bg-slate-500' : pct === 100 ? 'bg-emerald-500' : pct > 0 ? 'bg-amber-400' : 'bg-rose-500';

  return (
    <div className="p-4 bg-slate-800 m-4 rounded-lg">
      <div className="flex items-center justify-between text-xs text-slate-400 mb-1.5">
        <span>{t('header.syncHealth')}</span>
        <span className="font-mono tabular-nums text-slate-300">{total > 0 ? `${pct}%` : '—'}</span>
      </div>
      <div className="w-full bg-slate-700 h-1.5 rounded-full mb-2 overflow-hidden">
        <div className={`${barCls} h-full rounded-full transition-all duration-300`} style={{ width: `${total > 0 ? Math.max(4, pct) : 0}%` }} />
      </div>
      <div className="flex justify-between text-[10px] text-slate-300 gap-2">
        <span className="truncate">{total > 0 ? t('header.onlineChannels', { online, total }) : t('header.noChannels')}</span>
        <span className="font-mono shrink-0">{version}</span>
      </div>
    </div>
  );
}

/** 懒加载视图切换时的占位 */
function ViewFallback(): React.JSX.Element {
  return (
    <div className="flex items-center justify-center py-24 text-slate-400">
      <Loader2 className="w-6 h-6 animate-spin" />
    </div>
  );
}

/** 顶栏网关连接状态徽章（真实反映 WS 与通道健康状态） */
function GatewayStatusBadge() {
  const status = useRuntime((s) => s.status);
  const channels = useRuntime((s) => s.channels);
  const { t } = useI18n();

  const list = Object.values(channels);
  const hasDegraded = status === 'live' && list.length > 0 && list.every((c) => c.state !== 'online');

  const config =
    status === 'live'
      ? hasDegraded
        ? { cls: 'bg-amber-50 text-amber-700 border-amber-200', dot: 'bg-amber-500', label: t('header.degraded') }
        : { cls: 'bg-emerald-50 text-emerald-700 border-emerald-200', dot: 'bg-emerald-500 animate-pulse', label: t('header.live') }
      : status === 'connecting'
        ? { cls: 'bg-amber-100 text-amber-700 border-amber-200', dot: 'bg-amber-400 animate-pulse', label: t('header.connecting') }
        : { cls: 'bg-rose-100 text-rose-700 border-rose-200', dot: 'bg-rose-500', label: t('header.offline') };

  return (
    <span
      className={`hidden sm:inline-flex items-center gap-1.5 text-xs px-2 py-0.5 rounded-full border font-medium ${config.cls}`}
    >
      <span className={`w-1.5 h-1.5 rounded-full ${config.dot}`} />
      {config.label}
    </span>
  );
}
