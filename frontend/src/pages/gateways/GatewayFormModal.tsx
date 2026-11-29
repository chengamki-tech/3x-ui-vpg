import { useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Col,
  Form,
  Input,
  InputNumber,
  Modal,
  Row,
  Select,
  Spin,
  Switch,
  message,
} from 'antd';
import { FormProvider, useForm } from 'react-hook-form';

import type { Gateway } from '@/schemas/gateway';
import { GatewayFormSchema, type GatewayFormValues } from '@/schemas/gateway';
import { FormField, rhfZodValidate } from '@/components/form/rhf';
import type { Msg } from '@/utils';

type Mode = 'add' | 'edit';

interface GatewayFormModalProps {
  open: boolean;
  mode: Mode;
  gateway: Gateway | null;
  availableCountries: string[];
  existingCountries: string[];
  save: (payload: Partial<Gateway>) => Promise<Msg<unknown>>;
  onOpenChange: (open: boolean) => void;
}

function defaultValues(): GatewayFormValues {
  return {
    country: '',
    label: '',
    sources: 'both',
    targetExits: 4,
    enable: true,
  };
}

function isNoExitError(msg: Msg<unknown> | null | undefined): boolean {
  const text = (msg?.msg || '').toLowerCase();
  return text.includes('no_qualified_exit') || text.includes('no available exit');
}

export default function GatewayFormModal({
  open,
  mode,
  gateway,
  availableCountries,
  existingCountries,
  save,
  onOpenChange,
}: GatewayFormModalProps) {
  const { t } = useTranslation();
  const methods = useForm<GatewayFormValues>({ defaultValues: defaultValues() });
  const [messageApi, messageContextHolder] = message.useMessage();

  const [submitting, setSubmitting] = useState(false);
  const [formError, setFormError] = useState('');

  const countryOptions = useMemo(() => {
    if (mode === 'edit' && gateway) return [gateway.country];
    return availableCountries.filter((country) => !existingCountries.includes(country));
  }, [mode, gateway, availableCountries, existingCountries]);

  // Reset during render, not in an effect, so the first frame is already clean.
  const [synced, setSynced] = useState<{ mode: string; gateway: Gateway | null } | null>(null);
  if (!open) {
    if (synced) setSynced(null);
  } else if (!synced || synced.mode !== mode || synced.gateway !== (gateway ?? null)) {
    setSynced({ mode, gateway: gateway ?? null });
    const base = defaultValues();
    const next: GatewayFormValues =
      mode === 'edit' && gateway
        ? {
            ...base,
            id: gateway.id,
            country: gateway.country,
            label: gateway.label ?? '',
            sources: gateway.sources,
            targetExits: gateway.targetExits,
            enable: gateway.enable ?? true,
          }
        : base;
    methods.reset(next);
    setFormError('');
  }

  const title = useMemo(
    () => (mode === 'edit' ? t('pages.gateways.editGateway') : t('pages.gateways.createGateway')),
    [mode, t],
  );

  async function onFinish(values: GatewayFormValues) {
    const result = GatewayFormSchema.safeParse(values);
    if (!result.success) {
      messageApi.error(t(result.error.issues[0]?.message ?? 'pages.gateways.toasts.fillRequired'));
      return;
    }
    setSubmitting(true);
    setFormError('');
    try {
      const payload: Partial<Gateway> = {
        id: result.data.id,
        country: result.data.country,
        label: result.data.label?.trim() || undefined,
        sources: result.data.sources,
        targetExits: result.data.targetExits,
        enable: result.data.enable,
      };
      const msg = await save(payload);
      if (msg?.success) {
        onOpenChange(false);
        return;
      }
      if (isNoExitError(msg)) {
        setFormError(t('pages.gateways.noExitAvailable'));
        return;
      }
      setFormError(msg?.msg || t('pages.gateways.toasts.saveFailed'));
    } finally {
      setSubmitting(false);
    }
  }

  function close() {
    if (!submitting) onOpenChange(false);
  }

  return (
    <>
      {messageContextHolder}
      <Modal
        open={open}
        title={title}
        confirmLoading={submitting}
        okText={t('save')}
        cancelText={t('cancel')}
        mask={{ closable: false }}
        width="560px"
        onOk={methods.handleSubmit(onFinish)}
        onCancel={close}
      >
        <FormProvider {...methods}>
          <Form layout="vertical">
            <Row gutter={16}>
              <Col xs={24} md={12}>
                <FormField
                  label={t('pages.gateways.country')}
                  name="country"
                  rules={{ validate: rhfZodValidate(GatewayFormSchema.shape.country) }}
                >
                  <Select
                    disabled={mode === 'edit'}
                    showSearch
                    placeholder={t('pages.gateways.countryPlaceholder')}
                    options={countryOptions.map((country) => ({ value: country, label: country }))}
                  />
                </FormField>
              </Col>
              <Col xs={24} md={12}>
                <FormField label={t('pages.gateways.label')} name="label">
                  <Input placeholder={t('pages.gateways.labelPlaceholder')} />
                </FormField>
              </Col>
            </Row>

            <Row gutter={16}>
              <Col xs={24} md={12}>
                <FormField
                  label={t('pages.gateways.sources')}
                  name="sources"
                  tooltip={t('pages.gateways.sourcesHint')}
                >
                  <Select
                    options={[
                      { value: 'both', label: t('pages.gateways.sourceBoth') },
                      { value: 'vpngate', label: t('pages.gateways.sourceVpngate') },
                      { value: 'socks5', label: t('pages.gateways.sourceSocks5') },
                    ]}
                  />
                </FormField>
              </Col>
              <Col xs={24} md={12}>
                <FormField
                  label={t('pages.gateways.targetExits')}
                  name="targetExits"
                  tooltip={t('pages.gateways.targetExitsHint')}
                  rules={{ validate: rhfZodValidate(GatewayFormSchema.shape.targetExits) }}
                >
                  <InputNumber min={1} max={10} style={{ width: '100%' }} />
                </FormField>
              </Col>
            </Row>

            <FormField label={t('pages.gateways.enable')} name="enable" valueProp="checked">
              <Switch />
            </FormField>

            {mode === 'add' && countryOptions.length === 0 && (
              <Alert
                type="info"
                showIcon
                style={{ marginBottom: 16 }}
                title={t('pages.gateways.allCountriesHaveGateways')}
              />
            )}

            {submitting && (
              <Alert
                type="info"
                showIcon
                style={{ marginBottom: 16 }}
                title={
                  <span>
                    <Spin size="small" style={{ marginInlineEnd: 8 }} />
                    {t('pages.gateways.probing')}
                  </span>
                }
              />
            )}

            {formError && (
              <Alert type="error" showIcon title={formError} style={{ marginBottom: 16 }} />
            )}
          </Form>
        </FormProvider>
      </Modal>
    </>
  );
}
