import { jsonRequest, request } from '../../shared/api';

export interface User {
  username: string;
  role: 'admin' | 'viewer';
}

export const getSession = () => request<User>('/session');
export const login = (username: string, password: string) =>
  request<User>('/login', jsonRequest('POST', { username, password }));
export const logout = () => request<void>('/logout', { method: 'POST' });
