import { jsonRequest, request } from '../../shared/api';

export interface User {
  username: string;
  role: 'admin' | 'viewer';
}

export const getSession = () => request<User>('/session');
export const getSetup = () => request<{ required: boolean }>('/setup');
export const registerInitialAdmin = (username: string, password: string) =>
  request<User>('/setup', jsonRequest('POST', { username, password }));
export const createUser = (username: string, password: string, role: User['role']) =>
  request<User>('/users', jsonRequest('POST', { username, password, role }));
export const login = (username: string, password: string) =>
  request<User>('/login', jsonRequest('POST', { username, password }));
export const logout = () => request<void>('/logout', { method: 'POST' });
