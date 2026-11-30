import { describe, expect, it, vi } from 'vitest';
import { fireEvent, waitFor } from '@testing-library/react';

import OutboundsTab from '@/pages/xray/outbounds/OutboundsTab';
import RuleFormModal from '@/pages/xray/routing/RuleFormModal';
import BalancerFormModal from '@/pages/xray/balancers/BalancerFormModal';
import Socks5PoolDrawer from '@/pages/gateways/Socks5PoolDrawer';
import { HttpUtil, Msg } from '@/utils';
import { renderWithProviders } from './test-utils';

describe('gateway Xray and pool UI', () => {
  it('lists gateway outbounds on the Outbounds tab with their relay address', () => {
    const { container } = renderWithProviders(
      <OutboundsTab
        templateSettings={{ outbounds: [{ tag: 'direct', protocol: 'freedom' }] }}
        setTemplateSettings={vi.fn()}
        outboundsTraffic={[]}
        outboundTestStates={{}}
        subscriptionTestStates={{}}
        testingAll={false}
        inboundTags={[]}
        gatewayOutbounds={[
          {
            tag: 'gw-us-id-boise-01',
            protocol: 'socks',
            settings: { servers: [{ address: '172.18.0.1', port: 31080 }] },
          },
        ]}
        gatewayOutboundTags={['gw-us-id-boise-01']}
        isMobile={false}
        onResetTraffic={vi.fn()}
        onTest={vi.fn()}
        onTestSubscription={vi.fn()}
        onTestAll={vi.fn()}
        onShowWarp={vi.fn()}
        onShowNord={vi.fn()}
        onShowPia={vi.fn()}
      />,
    );

    expect(container.textContent).toContain('From gateways (read-only)');
    expect(container.textContent).toContain('gw-us-id-boise-01');
    expect(container.textContent).toContain('172.18.0.1:31080');
  });

  it('groups gateway exit tags by country in RuleFormModal outbound selector', async () => {
    const { getByLabelText } = renderWithProviders(
      <RuleFormModal
        open
        rule={null}
        inboundTags={[]}
        outboundTags={['', 'direct', 'gw-us-id-boise-01', 'gw-jp']}
        balancerTags={['']}
        onClose={vi.fn()}
        onConfirm={vi.fn()}
      />,
    );

    fireEvent.mouseDown(getByLabelText(/outbound tag/i));

    await waitFor(() => {
      const dropdown = document.querySelector('.ant-select-dropdown');
      expect(dropdown?.textContent).toContain('Gateway · US');
      expect(dropdown?.textContent).toContain('Gateway · JP');
      expect(dropdown?.textContent).toContain('gw-us-id-boise-01');
      expect(dropdown?.textContent).toContain('gw-jp');
    });
  });

  it('offers country-wide gateway prefixes in BalancerFormModal selector options', async () => {
    renderWithProviders(
      <BalancerFormModal
        open
        balancer={null}
        outboundTags={['direct', 'gw-us-id-boise-01', 'gw-jp']}
        balancerTags={[]}
        balancers={[]}
        templateSettings={null}
        otherTags={[]}
        onClose={vi.fn()}
        onConfirm={vi.fn()}
      />,
    );

    const selectorInput = document.querySelectorAll('.ant-select-input')[1] as HTMLElement;
    fireEvent.mouseDown(selectorInput);

    await waitFor(() => {
      const dropdown = document.querySelector('.ant-select-dropdown');
      expect(dropdown?.textContent).toContain('gw-us (All US gateway exits)');
      expect(dropdown?.textContent).toContain('gw-jp (All JP gateway exits)');
    });
  });

  it('displays HTTPS and SOCKS5 scheme badges in Socks5PoolDrawer', async () => {
    vi.spyOn(HttpUtil, 'get').mockResolvedValue(
      new Msg(true, '', [
        {
          id: 'us-ca-san-diego-01',
          country: 'US',
          region: 'CA',
          city: 'san-diego',
          host: 'proxy.example.com',
          port: 7159,
          inUse: false,
        },
        {
          id: 'us-wa-seattle-01',
          country: 'US',
          region: 'WA',
          city: 'seattle',
          host: 'proxy.example.com',
          port: 8443,
          scheme: 'https',
          inUse: true,
        },
      ]),
    );

    renderWithProviders(<Socks5PoolDrawer open onClose={vi.fn()} />);

    await waitFor(() => {
      const body = document.body.textContent ?? '';
      expect(body).toContain('SOCKS5');
      expect(body).toContain('proxy.example.com:7159');
      expect(body).toContain('HTTPS');
      expect(body).toContain('proxy.example.com:8443');
    });
  });
});
