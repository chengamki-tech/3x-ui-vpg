import { useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import {
  Button,
  Card,
  Col,
  ConfigProvider,
  Layout,
  Modal,
  Result,
  Row,
  Select,
  Spin,
  Statistic,
  message,
} from 'antd';
import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  ExclamationCircleOutlined,
  ApiOutlined,
  GlobalOutlined,
  PlusOutlined,
} from '@ant-design/icons';

import { useTheme } from '@/hooks/useTheme';
import { useMediaQuery } from '@/hooks/useMediaQuery';
import { useGatewaysQuery } from '@/api/queries/useGatewaysQuery';
import type { Exit, Gateway } from '@/api/queries/useGatewaysQuery';
import { useGatewayMutations } from '@/api/queries/useGatewayMutations';
import AppSidebar from '@/layouts/AppSidebar';
import GatewayCard from './GatewayCard';
import GatewayFormModal from './GatewayFormModal';
import Socks5PoolDrawer from './Socks5PoolDrawer';
import { gatewayCountries } from './gatewayUtils';
import { setMessageInstance } from '@/utils/messageBus';

export default function GatewaysPage() {
  const { t } = useTranslation();
  const { isDark, isUltra, antdThemeConfig } = useTheme();
  const { isMobile } = useMediaQuery();
  const [modal, modalContextHolder] = Modal.useModal();
  const [messageApi, messageContextHolder] = message.useMessage();
  useEffect(() => {
    setMessageInstance(messageApi);
  }, [messageApi]);

  const { gateways, loading, fetched, fetchError, refetch, totals } = useGatewaysQuery();
  const { create, update, remove, setEnable, sync, swapExit, setExitEnable, deleteExit, testExit } =
    useGatewayMutations();

  const [formOpen, setFormOpen] = useState(false);
  const [formMode, setFormMode] = useState<'add' | 'edit'>('add');
  const [formGateway, setFormGateway] = useState<Gateway | null>(null);
  const [filterCountry, setFilterCountry] = useState('all');
  const [poolOpen, setPoolOpen] = useState(false);

  const countries = useMemo(() => gatewayCountries(gateways), [gateways]);
  const existingCountries = useMemo(
    () => gateways.map((gateway) => gateway.country.toUpperCase()),
    [gateways],
  );
  const visibleGateways = useMemo(
    () =>
      filterCountry === 'all'
        ? gateways
        : gateways.filter((gateway) => gateway.country.toUpperCase() === filterCountry),
    [gateways, filterCountry],
  );

  const onAdd = useCallback(() => {
    setFormMode('add');
    setFormGateway(null);
    setFormOpen(true);
  }, []);

  const onEdit = useCallback((gateway: Gateway) => {
    setFormMode('edit');
    setFormGateway({ ...gateway });
    setFormOpen(true);
  }, []);

  const onSave = useCallback(
    async (payload: Partial<Gateway>) => {
      if (formMode === 'edit' && formGateway?.id) {
        const msg = await update(formGateway.id, payload);
        if (msg?.success) messageApi.success(t('pages.gateways.toasts.updated'));
        return msg;
      }
      const msg = await create(payload);
      if (msg?.success) messageApi.success(t('pages.gateways.toasts.created'));
      return msg;
    },
    [formMode, formGateway, update, create, messageApi, t],
  );

  const onDelete = useCallback(
    (gateway: Gateway) => {
      modal.confirm({
        title: t('pages.gateways.deleteConfirmTitle', { name: gateway.label || gateway.country }),
        content: t('pages.gateways.deleteConfirmContent'),
        okText: t('delete'),
        okType: 'danger',
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await remove(gateway.id);
          if (msg?.success) messageApi.success(t('pages.gateways.toasts.deleted'));
        },
      });
    },
    [modal, t, remove, messageApi],
  );

  const onToggleEnable = useCallback(
    async (gateway: Gateway, next: boolean) => {
      await setEnable(gateway.id, next);
    },
    [setEnable],
  );

  const onSync = useCallback(
    async (gateway: Gateway) => {
      const msg = await sync(gateway.id);
      if (msg?.success) messageApi.success(t('pages.gateways.toasts.synced'));
    },
    [sync, messageApi, t],
  );

  const onSwapExit = useCallback(
    (gateway: Gateway, exit: Exit) => {
      modal.confirm({
        title: t('pages.gateways.swapConfirmTitle', { label: exit.label || exit.exitId }),
        content: t('pages.gateways.swapConfirmContent'),
        okText: t('pages.gateways.swapExit'),
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await swapExit(gateway.id, exit.exitId);
          if (msg?.success) messageApi.success(t('pages.gateways.toasts.swapStarted'));
        },
      });
    },
    [modal, t, swapExit, messageApi],
  );

  const onToggleExit = useCallback(
    async (gateway: Gateway, exit: Exit, next: boolean) => {
      await setExitEnable(gateway.id, exit.exitId, next);
    },
    [setExitEnable],
  );

  const onTestExit = useCallback(
    async (gateway: Gateway, exit: Exit) => {
      const msg = await testExit(gateway.id, exit.exitId);
      if (msg?.success && msg.obj?.success) {
        messageApi.success(
          t('pages.gateways.testOk', { ms: msg.obj.latencyMs ?? msg.obj.delay ?? 0 }),
        );
      } else {
        messageApi.error(msg?.obj?.error || msg?.msg || t('pages.gateways.testFailed'));
      }
    },
    [testExit, messageApi, t],
  );

  const onDeleteExit = useCallback(
    (gateway: Gateway, exit: Exit) => {
      modal.confirm({
        title: t('pages.gateways.deleteExitConfirmTitle', { label: exit.label || exit.exitId }),
        content: t('pages.gateways.deleteExitConfirmContent'),
        okText: t('delete'),
        okType: 'danger',
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await deleteExit(gateway.id, exit.exitId);
          if (msg?.success) messageApi.success(t('pages.gateways.toasts.deleted'));
        },
      });
    },
    [modal, t, deleteExit, messageApi],
  );

  const pageClass = useMemo(() => {
    const classes = ['gateways-page'];
    if (isDark) classes.push('is-dark');
    if (isUltra) classes.push('is-ultra');
    return classes.join(' ');
  }, [isDark, isUltra]);

  return (
    <ConfigProvider theme={antdThemeConfig}>
      {messageContextHolder}
      {modalContextHolder}
      <Layout className={pageClass}>
        <AppSidebar />

        <Layout className="content-shell">
          <Layout.Content id="content-layout" className="content-area">
            <Spin
              aria-live="off"
              spinning={!fetched}
              delay={200}
              description={t('loading')}
              size="large"
            >
              {!fetched ? (
                <div className="loading-spacer" />
              ) : fetchError ? (
                <Result
                  status="error"
                  title={t('somethingWentWrong')}
                  subTitle={fetchError || t('pages.gateways.toasts.loadFailed')}
                  extra={
                    <Button type="primary" loading={loading} onClick={() => refetch()}>
                      {t('refresh')}
                    </Button>
                  }
                />
              ) : (
                <Row gutter={[isMobile ? 8 : 16, isMobile ? 8 : 12]}>
                  <Col span={24}>
                    <Card size="small" hoverable className="summary-card">
                      <Row gutter={[16, isMobile ? 16 : 12]}>
                        <Col xs={12} sm={12} md={6}>
                          <Statistic
                            title={t('pages.gateways.totalGateways')}
                            value={String(totals.total)}
                            prefix={<GlobalOutlined aria-hidden />}
                          />
                        </Col>
                        <Col xs={12} sm={12} md={6}>
                          <Statistic
                            title={t('pages.gateways.activeGateways')}
                            value={String(totals.active)}
                            prefix={
                              <CheckCircleOutlined
                                aria-hidden
                                style={{ color: 'var(--ant-color-success)' }}
                              />
                            }
                          />
                        </Col>
                        <Col xs={12} sm={12} md={6}>
                          <Statistic
                            title={t('pages.gateways.degradedGateways')}
                            value={String(totals.degraded)}
                            prefix={
                              <ExclamationCircleOutlined
                                aria-hidden
                                style={{ color: 'var(--ant-color-warning)' }}
                              />
                            }
                          />
                        </Col>
                        <Col xs={12} sm={12} md={6}>
                          <Statistic
                            title={t('pages.gateways.downGateways')}
                            value={String(totals.down)}
                            prefix={
                              <CloseCircleOutlined
                                aria-hidden
                                style={{ color: 'var(--ant-color-error)' }}
                              />
                            }
                          />
                        </Col>
                      </Row>
                    </Card>
                  </Col>

                  <Col span={24}>
                    <Card size="small" hoverable>
                      <Row gutter={[12, 12]} align="middle">
                        <Col>
                          <span>{t('pages.gateways.filterCountry')}</span>
                          <Select
                            aria-label={t('pages.gateways.filterCountry')}
                            value={filterCountry}
                            onChange={setFilterCountry}
                            style={{ width: 160, marginInlineStart: 8 }}
                            options={[
                              { value: 'all', label: t('pages.gateways.allCountries') },
                              ...countries.map((country) => ({ value: country, label: country })),
                            ]}
                          />
                        </Col>
                        <Col>
                          <Button
                            type="primary"
                            icon={<PlusOutlined aria-hidden />}
                            onClick={onAdd}
                          >
                            {t('pages.gateways.createGateway')}
                          </Button>
                        </Col>
                        <Col>
                          <Button
                            icon={<ApiOutlined aria-hidden />}
                            onClick={() => setPoolOpen(true)}
                          >
                            {t('pages.gateways.socks5Pool.title')}
                          </Button>
                        </Col>
                      </Row>
                    </Card>
                  </Col>

                  {visibleGateways.length === 0 ? (
                    <Col span={24}>
                      <Card size="small" hoverable>
                        <div className="card-empty">
                          <GlobalOutlined aria-hidden style={{ fontSize: 28, opacity: 0.5 }} />
                          <div>{t('noData')}</div>
                        </div>
                      </Card>
                    </Col>
                  ) : (
                    visibleGateways.map((gateway) => (
                      <Col key={gateway.id} span={24}>
                        <GatewayCard
                          gateway={gateway}
                          onEdit={onEdit}
                          onDelete={onDelete}
                          onToggleEnable={onToggleEnable}
                          onSync={onSync}
                          onSwapExit={onSwapExit}
                          onToggleExit={onToggleExit}
                          onTestExit={onTestExit}
                          onDeleteExit={onDeleteExit}
                        />
                      </Col>
                    ))
                  )}
                </Row>
              )}
            </Spin>
          </Layout.Content>
        </Layout>

        <GatewayFormModal
          open={formOpen}
          mode={formMode}
          gateway={formGateway}
          availableCountries={countries}
          existingCountries={existingCountries}
          save={onSave}
          onOpenChange={setFormOpen}
        />
        <Socks5PoolDrawer open={poolOpen} onClose={() => setPoolOpen(false)} />
      </Layout>
    </ConfigProvider>
  );
}
