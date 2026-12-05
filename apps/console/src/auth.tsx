import React, { createContext, useContext, useMemo } from 'react';
import type { ConsoleRole, ConsoleUser } from './api';

export const ROLE_RANK: Record<ConsoleRole, number> = {
  viewer: 1,
  operator: 2,
  engineer: 3,
  admin: 4,
};

export function hasRole(role: ConsoleRole | undefined | null, minRole: ConsoleRole): boolean {
  if (!role) return false;
  return (ROLE_RANK[role] ?? 0) >= (ROLE_RANK[minRole] ?? 99);
}

export const ROLE_MIN_HINT: Record<ConsoleRole, string> = {
  viewer: '需要只读及以上权限',
  operator: '需要操作员 (operator) 及以上权限',
  engineer: '需要工程师 (engineer) 及以上权限',
  admin: '需要管理员 (admin) 权限',
};

interface AuthContextValue {
  user: ConsoleUser;
  can: (minRole: ConsoleRole) => boolean;
}

const AuthContext = createContext<AuthContextValue>({
  user: { id: '', username: '', role: 'viewer' },
  can: () => false,
});

export function AuthProvider({
  user,
  children,
}: {
  user: ConsoleUser;
  children: React.ReactNode;
}): React.JSX.Element {
  const value = useMemo<AuthContextValue>(
    () => ({
      user,
      can: (minRole) => hasRole(user.role, minRole),
    }),
    [user],
  );
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  return useContext(AuthContext);
}
