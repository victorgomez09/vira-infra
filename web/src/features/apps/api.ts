import { jsonRequest, request } from '../../shared/api';

export interface Replica {
  placement_id: string;
  node_id: string;
}

export interface SecretRef {
  filename: string;
  mount_path: string;
}

export interface SecretInput extends SecretRef {
  content_base64: string;
}

export interface AppVolume {
  name: string;
  container_path: string;
  read_only?: boolean;
}

export interface Autoscaling {
  min_replicas: number;
  max_replicas: number;
  target_cpu_percent: number;
  desired_replicas?: number;
}

export interface AppBuild {
  repository: string;
  image: string;
  revision?: string;
  branch?: string;
  path?: string;
}

export interface AppInput {
  slug: string;
  image: string;
  internal_port: number;
  health_path: string;
  cpu_millicores: number;
  memory_bytes: number;
  env_vars: Record<string, string>;
  volumes?: AppVolume[];
  target_arch: string;
  domain: string;
  build?: AppBuild;
  pull_image?: boolean;
  migration_command?: string[];
  replicas?: Replica[];
  autoscaling?: Autoscaling;
  secrets?: SecretInput[];
  secret_changes?: { upsert: SecretInput[]; delete: string[] };
}

export interface App extends Omit<AppInput, 'secrets' | 'secret_changes' | 'replicas'> {
  app_id: string;
  config_version: number;
  replicas: Replica[] | null;
  secrets: SecretRef[] | null;
  deleting: boolean;
}

export const listApps = () => request<App[]>('/apps');
export const createApp = (input: AppInput) => request<App>('/apps', jsonRequest('POST', input));
export const updateApp = (id: string, input: AppInput) => request<App>(`/apps/${encodeURIComponent(id)}`, jsonRequest('PUT', input));
export const deleteApp = (id: string) => request<void>(`/apps/${encodeURIComponent(id)}`, { method: 'DELETE' });
