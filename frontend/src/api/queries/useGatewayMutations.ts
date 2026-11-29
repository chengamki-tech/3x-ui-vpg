import { useMutation, useQueryClient } from '@tanstack/react-query';

import { HttpUtil, Msg } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { keys } from '@/api/queryKeys';
import type { Gateway } from '@/api/queries/useGatewaysQuery';
import { ExitTestResultSchema, type ExitTestResult } from '@/schemas/gateway';
import {
  gatewayExitDeleteUrl,
  gatewayExitSetEnableUrl,
  gatewayExitSwapUrl,
  gatewayExitTestUrl,
} from '@/pages/gateways/gatewayUtils';

export type { ExitTestResult };

export function useGatewayMutations() {
  const queryClient = useQueryClient();
  const invalidate = () => {
    queryClient.invalidateQueries({ queryKey: keys.gateways.root() });
  };

  const createMut = useMutation({
    mutationFn: (payload: Partial<Gateway>) => HttpUtil.post('/panel/api/gateways/add', payload),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const updateMut = useMutation({
    mutationFn: ({ id, payload }: { id: number; payload: Partial<Gateway> }) =>
      HttpUtil.post(`/panel/api/gateways/update/${id}`, payload),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const removeMut = useMutation({
    mutationFn: (id: number) => HttpUtil.post(`/panel/api/gateways/del/${id}`),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const setEnableMut = useMutation({
    mutationFn: ({ id, enable }: { id: number; enable: boolean }) =>
      HttpUtil.post(`/panel/api/gateways/setEnable/${id}`, { enable }),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const syncMut = useMutation({
    mutationFn: (id: number) => HttpUtil.post(`/panel/api/gateways/${id}/sync`),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const swapMut = useMutation({
    mutationFn: ({ gatewayId, exitId }: { gatewayId: number; exitId: string }) =>
      HttpUtil.post(gatewayExitSwapUrl(gatewayId, exitId)),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const setExitEnableMut = useMutation({
    mutationFn: ({
      gatewayId,
      exitId,
      enable,
    }: {
      gatewayId: number;
      exitId: string;
      enable: boolean;
    }) => HttpUtil.post(gatewayExitSetEnableUrl(gatewayId, exitId), { enable }),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const deleteExitMut = useMutation({
    mutationFn: ({ gatewayId, exitId }: { gatewayId: number; exitId: string }) =>
      HttpUtil.post(gatewayExitDeleteUrl(gatewayId, exitId)),
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  const testExitMut = useMutation({
    mutationFn: async ({
      gatewayId,
      exitId,
    }: {
      gatewayId: number;
      exitId: string;
    }): Promise<Msg<ExitTestResult>> => {
      const raw = await HttpUtil.post(gatewayExitTestUrl(gatewayId, exitId));
      return parseMsg(raw, ExitTestResultSchema, 'gateways/exit-test');
    },
    onSuccess: (msg) => {
      if (msg?.success) invalidate();
    },
  });

  return {
    create: (payload: Partial<Gateway>) => createMut.mutateAsync(payload),
    update: (id: number, payload: Partial<Gateway>) => updateMut.mutateAsync({ id, payload }),
    remove: (id: number) => removeMut.mutateAsync(id),
    setEnable: (id: number, enable: boolean) => setEnableMut.mutateAsync({ id, enable }),
    sync: (id: number) => syncMut.mutateAsync(id),
    swapExit: (gatewayId: number, exitId: string) =>
      swapMut.mutateAsync({ gatewayId, exitId }),
    setExitEnable: (gatewayId: number, exitId: string, enable: boolean) =>
      setExitEnableMut.mutateAsync({ gatewayId, exitId, enable }),
    deleteExit: (gatewayId: number, exitId: string) =>
      deleteExitMut.mutateAsync({ gatewayId, exitId }),
    testExit: (gatewayId: number, exitId: string): Promise<Msg<ExitTestResult>> =>
      testExitMut.mutateAsync({ gatewayId, exitId }),
  };
}
