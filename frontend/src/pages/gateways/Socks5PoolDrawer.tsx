import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Drawer, Input, Popconfirm, Space, Table, Tag, Typography } from 'antd';
import { DeleteOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { HttpUtil } from '@/utils';
import { parseMsg } from '@/utils/zodValidate';
import { keys } from '@/api/queryKeys';
import {
  Socks5ExitListSchema,
  Socks5ImportResultSchema,
  type Socks5Exit,
  type Socks5ExitInput,
} from '@/schemas/gateway';
import { parseSocks5Lines } from './gatewayUtils';

const KNOWN_REJECTIONS = [
  'invalid_proxy_url',
  'invalid_country',
  'country_not_enabled',
  'invalid_region',
  'duplicate_endpoint',
  'invalid_exit',
];

interface Socks5PoolDrawerProps {
  open: boolean;
  onClose: () => void;
}

async function fetchPool(): Promise<Socks5Exit[]> {
  const msg = await HttpUtil.get('/panel/api/gateways/socks5/list', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to load the SOCKS5 pool');
  const validated = parseMsg(msg, Socks5ExitListSchema, 'gateways/socks5/list');
  return Array.isArray(validated.obj) ? validated.obj : [];
}

export default function Socks5PoolDrawer({ open, onClose }: Socks5PoolDrawerProps) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [text, setText] = useState('');
  const [defaultCountry, setDefaultCountry] = useState('US');
  const [outcome, setOutcome] = useState<{ added: number; problems: string[] } | null>(null);

  const pool = useQuery({ queryKey: keys.gateways.socks5(), queryFn: fetchPool, enabled: open });
  const refresh = () => queryClient.invalidateQueries({ queryKey: keys.gateways.socks5() });

  const importMut = useMutation({
    mutationFn: (exits: Socks5ExitInput[]) =>
      HttpUtil.post(
        '/panel/api/gateways/socks5/add',
        { exits },
        { headers: { 'Content-Type': 'application/json' } },
      ),
  });
  const deleteMut = useMutation({
    mutationFn: (id: string) =>
      HttpUtil.post(`/panel/api/gateways/socks5/del/${encodeURIComponent(id)}`),
    onSuccess: (msg) => {
      if (msg?.success) refresh();
    },
  });

  const onImport = async () => {
    const lines = parseSocks5Lines(text, defaultCountry.trim() || 'US');
    if (lines.length === 0) {
      setOutcome({ added: 0, problems: [t('pages.gateways.socks5Pool.noLinks')] });
      return;
    }
    const msg = await importMut.mutateAsync(lines.map((line) => line.exit));
    if (!msg?.success) {
      setOutcome({ added: 0, problems: [msg?.msg || t('pages.gateways.toasts.saveFailed')] });
      return;
    }
    const result = parseMsg(msg, Socks5ImportResultSchema, 'gateways/socks5/add').obj;
    const problems = (result?.rejected ?? []).map(({ index, error }) =>
      t('pages.gateways.socks5Pool.rejectedLine', {
        line: lines[index]?.line ?? index + 1,
        reason: KNOWN_REJECTIONS.includes(error)
          ? t(`pages.gateways.socks5Pool.errors.${error}`)
          : error,
      }),
    );
    setOutcome({ added: result?.added?.length ?? 0, problems });
    if (problems.length === 0) setText('');
    refresh();
  };

  return (
    <Drawer
      title={t('pages.gateways.socks5Pool.title')}
      open={open}
      onClose={onClose}
      size="large"
      destroyOnHidden
    >
      <Space orientation="vertical" size="middle" style={{ width: '100%' }}>
        <Typography.Paragraph type="secondary" style={{ marginBottom: 0 }}>
          {t('pages.gateways.socks5Pool.hint')}
        </Typography.Paragraph>
        <Input.TextArea
          aria-label={t('pages.gateways.socks5Pool.links')}
          value={text}
          onChange={(event) => setText(event.target.value)}
          placeholder={
            'socks5://user:pass@proxy.example.com:1080 US CA San Diego\nhttps://user:pass@proxy.example.com:8443 US'
          }
          autoSize={{ minRows: 4, maxRows: 12 }}
          spellCheck={false}
        />
        <Space wrap>
          <span>{t('pages.gateways.socks5Pool.defaultCountry')}</span>
          <Input
            aria-label={t('pages.gateways.socks5Pool.defaultCountry')}
            value={defaultCountry}
            onChange={(event) => setDefaultCountry(event.target.value.toUpperCase())}
            maxLength={2}
            style={{ width: 64 }}
          />
          <Button type="primary" loading={importMut.isPending} onClick={onImport}>
            {t('pages.gateways.socks5Pool.import')}
          </Button>
        </Space>
        {outcome && (
          <Alert
            type={outcome.problems.length ? 'warning' : 'success'}
            showIcon
            message={t('pages.gateways.socks5Pool.importResult', {
              added: outcome.added,
              rejected: outcome.problems.length,
            })}
            description={
              outcome.problems.length ? (
                <ul style={{ margin: 0, paddingInlineStart: 18 }}>
                  {outcome.problems.map((problem) => (
                    <li key={problem}>{problem}</li>
                  ))}
                </ul>
              ) : undefined
            }
          />
        )}
        {pool.isError && <Alert type="error" showIcon message={String(pool.error)} />}
        <Table<Socks5Exit>
          size="small"
          rowKey="id"
          loading={pool.isFetching}
          dataSource={pool.data ?? []}
          pagination={{ pageSize: 20, hideOnSinglePage: true }}
          scroll={{ x: true }}
          columns={[
            { title: t('pages.gateways.socks5Pool.exitId'), dataIndex: 'id' },
            {
              title: t('pages.gateways.socks5Pool.location'),
              render: (_, exit) =>
                [exit.country, exit.region, exit.city].filter(Boolean).join(' / '),
            },
            {
              title: t('pages.gateways.socks5Pool.endpoint'),
              render: (_, exit) => (
                <Space size={6}>
                  <Tag color={exit.scheme === 'https' ? 'blue' : undefined}>
                    {(exit.scheme || 'socks5').toUpperCase()}
                  </Tag>
                  <span>{`${exit.host}:${exit.port}`}</span>
                </Space>
              ),
            },
            {
              title: t('pages.gateways.socks5Pool.state'),
              render: (_, exit) =>
                exit.inUse ? (
                  <Tag color="green">{t('pages.gateways.socks5Pool.inUse')}</Tag>
                ) : (
                  <Tag>{t('pages.gateways.socks5Pool.idle')}</Tag>
                ),
            },
            {
              title: '',
              render: (_, exit) => (
                <Popconfirm
                  title={t('pages.gateways.socks5Pool.deleteConfirm', { id: exit.id })}
                  okText={t('delete')}
                  cancelText={t('cancel')}
                  onConfirm={() => deleteMut.mutateAsync(exit.id)}
                  disabled={exit.inUse}
                >
                  <Button
                    type="text"
                    danger
                    disabled={exit.inUse}
                    aria-label={t('delete')}
                    icon={<DeleteOutlined aria-hidden />}
                  />
                </Popconfirm>
              ),
            },
          ]}
        />
      </Space>
    </Drawer>
  );
}
