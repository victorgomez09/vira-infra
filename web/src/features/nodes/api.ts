import { jsonRequest, request } from '../../shared/api';

export interface Node {
  node_id: string;
  hostname: string;
  wg_ip: string;
  arch: string;
  status: string;
  last_heartbeat_at: string;
}

export interface SSHProbeResult {
  kernel: string;
  architecture: string;
  distribution: string;
}

export const probeSSH = (host: string, port: number, username: string) =>
  request<SSHProbeResult>('/nodes/ssh-probe', jsonRequest('POST', { host, port, username }));

export const listNodes = () => request<Node[]>('/nodes');
export const getPlacements = (nodeID: string) =>
  request<unknown>(`/nodes/${encodeURIComponent(nodeID)}/placements`);
