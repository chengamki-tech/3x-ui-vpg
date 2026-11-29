import { useQuery } from '@tanstack/react-query';
import { useMemo } from 'react';

import { HttpUtil } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { ExitListSchema, GatewayListSchema } from '@/schemas/gateway';
import type { Exit, Gateway } from '@/schemas/gateway';
import { keys } from '@/api/queryKeys';
import { sortExitsByExitId } from '@/pages/gateways/gatewayUtils';

export type { Exit, Gateway };

export interface GatewayTotals {
  total: number;
  active: number;
  degraded: number;
  down: number;
}

async function fetchGateways(): Promise<Gateway[]> {
  const msg = await HttpUtil.get('/panel/api/gateways/list', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch gateways');
  const validated = parseMsg(msg, GatewayListSchema, 'gateways/list');
  return Array.isArray(validated.obj) ? validated.obj : [];
}

async function fetchExits(gatewayId: number): Promise<Exit[]> {
  const msg = await HttpUtil.get(`/panel/api/gateways/${gatewayId}/exits`, undefined, {
    silent: true,
  });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch exits');
  const validated = parseMsg(msg, ExitListSchema, 'gateways/exits');
  return Array.isArray(validated.obj) ? validated.obj : [];
}

export function useGatewaysQuery() {
  const query = useQuery({
    queryKey: keys.gateways.list(),
    queryFn: fetchGateways,
  });

  const gateways = useMemo(() => query.data ?? [], [query.data]);

  const totals = useMemo<GatewayTotals>(() => {
    let active = 0;
    let degraded = 0;
    let down = 0;
    for (const gateway of gateways) {
      if (gateway.status === 'active') active += 1;
      else if (gateway.status === 'degraded') degraded += 1;
      else if (gateway.status === 'down') down += 1;
    }
    return { total: gateways.length, active, degraded, down };
  }, [gateways]);

  return {
    gateways,
    totals,
    loading: query.isFetching,
    fetched: query.data !== undefined || query.isError,
    fetchError: query.error ? (query.error as Error).message : '',
    refetch: query.refetch,
  };
}

export function useGatewayExitsQuery(gatewayId: number) {
  const query = useQuery({
    queryKey: keys.gateways.exits(gatewayId),
    queryFn: () => fetchExits(gatewayId),
    enabled: gatewayId > 0,
  });

  // Sorted by ExitId here so every consumer renders the same stable order.
  const exits = useMemo(() => sortExitsByExitId(query.data ?? []), [query.data]);

  return {
    exits,
    loading: query.isFetching,
    fetched: query.data !== undefined || query.isError,
    fetchError: query.error ? (query.error as Error).message : '',
    refetch: query.refetch,
  };
}
