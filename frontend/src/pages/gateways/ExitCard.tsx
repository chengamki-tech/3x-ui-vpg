import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Space, Switch, Tag, Tooltip, Typography } from 'antd';
import {
  DeleteOutlined,
  LoadingOutlined,
  SwapOutlined,
  ThunderboltOutlined,
} from '@ant-design/icons';

import type { Exit } from '@/schemas/gateway';
import { exitJobState, formatSpeedBps, jobErrorMessageKey } from './gatewayUtils';

interface ExitCardProps {
  exit: Exit;
  onSwap: (exit: Exit) => void;
  onToggleEnable: (exit: Exit, next: boolean) => void;
  onTest: (exit: Exit) => Promise<void>;
  onDelete: (exit: Exit) => void;
}

const statusColor: Record<string, string> = {
  active: 'green',
  probing: 'blue',
  failed: 'red',
  disabled: 'default',
};

export default function ExitCard({
  exit,
  onSwap,
  onToggleEnable,
  onTest,
  onDelete,
}: ExitCardProps) {
  const { t } = useTranslation();
  const [testing, setTesting] = useState(false);

  const jobState = exitJobState(exit);
  const place = [exit.city, exit.region].filter(Boolean).join(', ');
  const ports = [
    exit.vlessPort ? `VLESS ${exit.vlessPort}` : '',
    exit.hy2Port ? `HY2 ${exit.hy2Port}` : '',
  ]
    .filter(Boolean)
    .join(' · ');

  async function handleTest() {
    setTesting(true);
    try {
      await onTest(exit);
    } finally {
      setTesting(false);
    }
  }

  return (
    <Card size="small" hoverable data-exit-id={exit.exitId}>
      <Space direction="vertical" size={4} style={{ width: '100%' }}>
        <Space wrap>
          <Typography.Text strong>{exit.label || exit.exitId}</Typography.Text>
          <Tag color={statusColor[exit.status] ?? 'default'}>
            {t(`pages.gateways.exitStatusValues.${exit.status}`)}
          </Tag>
          <Tag>
            {exit.kind === 'vpngate'
              ? t('pages.gateways.sourceVpngate')
              : t('pages.gateways.sourceSocks5')}
          </Tag>
          {jobState === 'pending' && (
            <Tag color="processing" icon={<LoadingOutlined aria-hidden />}>
              {t(`pages.gateways.exitJob.${exit.jobKind}`)}
            </Tag>
          )}
        </Space>
        {jobState === 'failed' && (
          <Alert
            type="error"
            showIcon
            message={t(`pages.gateways.exitJob.${exit.jobKind}Failed`, {
              reason: t(jobErrorMessageKey(exit.jobError ?? ''), { code: exit.jobError }),
            })}
          />
        )}
        {place && <Typography.Text type="secondary">{place}</Typography.Text>}
        <Space wrap size={[16, 0]}>
          <span>
            {t('pages.gateways.exitIp')}: {exit.exitIp || '-'}
          </span>
          <span>
            {t('pages.gateways.latency')}:{' '}
            {typeof exit.latencyMs === 'number' ? `${exit.latencyMs} ms` : '-'}
          </span>
          <span>
            {t('pages.gateways.speed')}: {formatSpeedBps(exit.speedBps)}
          </span>
          {ports && (
            <span>
              {t('pages.gateways.ports')}: {ports}
            </span>
          )}
        </Space>
        <Space wrap>
          <Tooltip title={t('pages.gateways.swapExit')}>
            <Button
              type="text"
              size="small"
              icon={<SwapOutlined aria-hidden />}
              aria-label={t('pages.gateways.swapExit')}
              disabled={jobState === 'pending'}
              onClick={() => onSwap(exit)}
            />
          </Tooltip>
          <Tooltip title={t('pages.gateways.testExit')}>
            <Button
              type="text"
              size="small"
              loading={testing}
              icon={<ThunderboltOutlined aria-hidden />}
              aria-label={t('pages.gateways.testExit')}
              onClick={handleTest}
            />
          </Tooltip>
          <Tooltip title={t('pages.gateways.deleteExit')}>
            <Button
              type="text"
              size="small"
              danger
              icon={<DeleteOutlined aria-hidden />}
              aria-label={t('pages.gateways.deleteExit')}
              onClick={() => onDelete(exit)}
            />
          </Tooltip>
          <Switch
            checked={exit.status !== 'disabled'}
            size="small"
            aria-label={t('pages.gateways.enable')}
            onChange={(next) => onToggleEnable(exit, next)}
          />
        </Space>
      </Space>
    </Card>
  );
}
