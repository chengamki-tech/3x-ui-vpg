import { useTranslation } from 'react-i18next';
import { Alert, Button, Card, Col, Row, Space, Spin, Switch, Tag, Tooltip, Typography } from 'antd';
import { DeleteOutlined, EditOutlined, ReloadOutlined } from '@ant-design/icons';

import { useGatewayExitsQuery } from '@/api/queries/useGatewaysQuery';
import type { Exit, Gateway } from '@/schemas/gateway';
import { countActiveExits, jobErrorMessageKey } from './gatewayUtils';
import ExitCard from './ExitCard';

interface GatewayCardProps {
  gateway: Gateway;
  onEdit: (gateway: Gateway) => void;
  onDelete: (gateway: Gateway) => void;
  onToggleEnable: (gateway: Gateway, next: boolean) => void;
  onSync: (gateway: Gateway) => void;
  onSwapExit: (gateway: Gateway, exit: Exit) => void;
  onToggleExit: (gateway: Gateway, exit: Exit, next: boolean) => void;
  onTestExit: (gateway: Gateway, exit: Exit) => Promise<void>;
  onDeleteExit: (gateway: Gateway, exit: Exit) => void;
}

const statusColor: Record<string, string> = {
  active: 'green',
  degraded: 'orange',
  down: 'red',
  creating: 'blue',
  failed: 'red',
};

export default function GatewayCard({
  gateway,
  onEdit,
  onDelete,
  onToggleEnable,
  onSync,
  onSwapExit,
  onToggleExit,
  onTestExit,
  onDeleteExit,
}: GatewayCardProps) {
  const { t } = useTranslation();
  const { exits, loading } = useGatewayExitsQuery(gateway.id);
  const activeCount = countActiveExits(exits);

  return (
    <Card
      size="small"
      hoverable
      title={
        <Space wrap>
          <Typography.Text strong>{gateway.country}</Typography.Text>
          {gateway.label && <Typography.Text>{gateway.label}</Typography.Text>}
          <Tag color={statusColor[gateway.status] ?? 'default'}>
            {t(`pages.gateways.statusValues.${gateway.status}`)}
          </Tag>
        </Space>
      }
      extra={
        <Space>
          <Tooltip title={t('pages.gateways.sync')}>
            <Button
              type="text"
              size="small"
              icon={<ReloadOutlined aria-hidden />}
              aria-label={t('pages.gateways.sync')}
              onClick={() => onSync(gateway)}
            />
          </Tooltip>
          <Tooltip title={t('edit')}>
            <Button
              type="text"
              size="small"
              icon={<EditOutlined aria-hidden />}
              aria-label={t('edit')}
              onClick={() => onEdit(gateway)}
            />
          </Tooltip>
          <Tooltip title={t('delete')}>
            <Button
              type="text"
              size="small"
              danger
              icon={<DeleteOutlined aria-hidden />}
              aria-label={t('delete')}
              onClick={() => onDelete(gateway)}
            />
          </Tooltip>
          <Switch
            checked={!!gateway.enable}
            size="small"
            aria-label={t('pages.gateways.enable')}
            onChange={(next) => onToggleEnable(gateway, next)}
          />
        </Space>
      }
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {gateway.status === 'failed' && (
          <Alert
            type="error"
            showIcon
            message={t('pages.gateways.createFailed', {
              reason: t(jobErrorMessageKey(gateway.jobError ?? ''), { code: gateway.jobError }),
            })}
          />
        )}
        <Space wrap size={[16, 4]}>
          <span>
            {t('pages.gateways.sources')}:{' '}
            {gateway.sources === 'both'
              ? t('pages.gateways.sourceBoth')
              : gateway.sources === 'vpngate'
                ? t('pages.gateways.sourceVpngate')
                : t('pages.gateways.sourceSocks5')}
          </span>
          <span>
            {t('pages.gateways.targetExits')}: {gateway.targetExits}
          </span>
          <span>
            {t('pages.gateways.activeExits', { active: activeCount, total: gateway.targetExits })}
          </span>
        </Space>

        <Typography.Text strong>{t('pages.gateways.exits')}</Typography.Text>
        {loading ? (
          <Spin size="small" />
        ) : exits.length === 0 ? (
          <Typography.Text type="secondary">{t('noData')}</Typography.Text>
        ) : (
          <Row gutter={[12, 12]}>
            {exits.map((exit) => (
              <Col key={exit.exitId} xs={24} md={12} xl={8}>
                <ExitCard
                  exit={exit}
                  onSwap={(e) => onSwapExit(gateway, e)}
                  onToggleEnable={(e, next) => onToggleExit(gateway, e, next)}
                  onTest={(e) => onTestExit(gateway, e)}
                  onDelete={(e) => onDeleteExit(gateway, e)}
                />
              </Col>
            ))}
          </Row>
        )}
      </Space>
    </Card>
  );
}
