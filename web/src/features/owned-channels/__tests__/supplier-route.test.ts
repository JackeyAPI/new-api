/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { expect, it } from 'vitest'

import {
  launchNotice,
  parseHosts,
  platformAutomation,
  routeSchema,
  supplierGrantForm,
} from '../lib/supplier-route'

const grant = {
  enabled: true,
  groups: ['sku'],
  hosts: 'api.vendor.example:8443',
  cap: '300',
}
it.each(['', ' \n\t'])(
  'treats blank host input %j as an empty list',
  (hosts) => {
    expect(supplierGrantForm.safeParse({ ...grant, hosts }).success).toBe(true)
    expect(parseHosts(hosts)).toEqual([])
  }
)
it.each([
  ',',
  ' ， , ',
  'api.localhost:443',
  '127.0.0.1',
  '10.10.1.2:443',
  '172.23.4.5',
  '192.168.2.10',
  '169.254.169.254',
  '100.64.0.1',
  '[::1]:443',
  '[fc01::1]',
  '[fe80::1]',
  '[2606:4700::1111]:65536',
  '[2001:::1]',
  'api.vendor.example:99999',
  '*.vendor.example',
  'https://api.vendor.example',
  'api.vendor.example/v1',
  'api.vendor.example?foo',
  'local host',
])('rejects malformed host input %j before requesting a proof', (hosts) => {
  const parsed = supplierGrantForm.safeParse({ ...grant, hosts })
  expect(parsed.success).toBe(false)
  expect(parsed.error?.issues[0].message).toBe(
    'Enter up to 128 exact hostnames without schemes, paths or wildcards.'
  )
})
it.each([
  '[2606:4700:4700::1111]',
  '[2001:4860:4860::8888]:8443',
  '8.8.8.8:443',
  '172.32.0.1',
])('allows public literal upstreams %s', (hosts) => {
  expect(supplierGrantForm.safeParse({ ...grant, hosts }).success).toBe(true)
})
it('allows 128 distinct hosts and rejects any extra host', () => {
  const hosts = Array.from({ length: 128 }, (_, i) => `h${i}.example`).join(
    '\n'
  )
  expect(supplierGrantForm.safeParse({ ...grant, hosts }).success).toBe(true)
  expect(
    supplierGrantForm.safeParse({ ...grant, hosts: `${hosts}\nextra.example` })
      .success
  ).toBe(false)
})
it('normalizes hosts, requires explicit bounded authorization, and always supports revocation', () => {
  expect(
    parseHosts('API.vendor.example,api.vendor.example\napi.vendor.example:8443')
  ).toEqual(['api.vendor.example', 'api.vendor.example:8443'])
  expect(supplierGrantForm.safeParse(grant).success).toBe(true)
  expect(supplierGrantForm.safeParse({ ...grant, groups: [] }).success).toBe(
    false
  )
  expect(supplierGrantForm.safeParse({ ...grant, cap: '0' }).success).toBe(
    false
  )
  expect(supplierGrantForm.safeParse({ ...grant, cap: '1000' }).success).toBe(
    true
  )
  expect(
    supplierGrantForm.safeParse({
      enabled: false,
      hosts: '',
      groups: [],
      cap: '',
    }).success
  ).toBe(true)
})
it('limits assigned groups in UTF-8 bytes and respects a configurable cap', () => {
  const overlong = '客户'.repeat(11)
  const input = routeSchema(300, ['sku', 'other', overlong])
  expect(
    input.safeParse({ groups: ['sku', 'other'], weight: 300 }).success
  ).toBe(true)
  expect(
    input.safeParse({ groups: ['sku', 'other'], weight: 301 }).success
  ).toBe(false)
  expect(
    input.safeParse({ groups: ['sku', 'unknown'], weight: 20 }).success
  ).toBe(false)
  expect(input.safeParse({ groups: [overlong], weight: 20 }).success).toBe(
    false
  )
})
it('allows only safe automation metadata, accepting server timestamps encoded as strings', () => {
  expect(platformAutomation('{')).toBeUndefined()
  expect(
    platformAutomation(
      '{"automation_state":"braked","share_alert_at":"1000","unexpected":"private"}'
    )
  ).toEqual({ automation_state: 'braked', share_alert_at: 1000 })
  expect(
    platformAutomation(
      '{"automation_state":"manual","cooldown_until":"broken"}'
    )
  ).toBeUndefined()
})
it.each([
  [
    'platform_blocked',
    'Disabled by the platform. Contact an administrator to re-enable this channel.',
  ],
  ['invalid_grant', 'Check the authorized groups, host and weight.'],
  ['empty_pool', 'The first channel in a pool requires platform review.'],
  ['price_missing', 'Model price missing. Ask the platform to set it.'],
  ['probe_failed', 'Stream check failed. Check the key and deployment.'],
  ['__proto__', 'Activation was not confirmed. Check the channel status.'],
])(
  'presents localized launch rejection %s without passing through arbitrary errors',
  (reason, message) => {
    expect(
      launchNotice({ id: 1, launches: [{ id: 1, state: 'failed', reason }] })
    ).toBe(message)
  }
)

it('accepts both supplier priorities, rejects other values and reports partial batch failures', () => {
  const schema = routeSchema(100, ['sku'])
  const route = { groups: ['sku'], weight: 100 }
  for (const priority of [0, 1]) {
    expect(schema.parse({ ...route, priority }).priority).toBe(priority)
  }
  for (const priority of [-1, 2, 0.5, '1']) {
    expect(schema.safeParse({ ...route, priority }).success).toBe(false)
  }
  expect(
    launchNotice({
      id: 1,
      ids: [1, 2],
      launches: [
        { id: 1, state: 'active' },
        { id: 2, state: 'failed', reason: 'price_missing' },
      ],
    })
  ).toBe('Model price missing. Ask the platform to set it.')
})

it('does not treat partial launch replies as a completed batch', () => {
  expect(
    launchNotice({
      id: 11,
      ids: [11, 12],
      launches: [{ id: 11, state: 'active' }],
    })
  ).toBe('Activation was not confirmed. Check the channel status.')
})
