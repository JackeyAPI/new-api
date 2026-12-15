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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import type {
  OwnedChannel,
  SupplierGrant,
} from '@/features/owned-channels/types'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { ChannelMutateDrawer } from '../drawers/channel-mutate-drawer'

const auth = useAuthStore.getState().auth
const draft: OwnedChannel = {
  id: 42,
  owned_approved_at: 0,
  service_state: 'pending',
  last_call_at: null,
  activity_available: true,
  name: 'Supplier draft',
  type: 1,
  status: 2,
  models: 'custom-model',
  base_url: 'https://saved.example',
  platform_blocked: false,
  remark: 'supplied remark',
}

function renderDrawer(row?: OwnedChannel, grant?: SupplierGrant) {
  const onOpenChange = vi.fn()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <ChannelMutateDrawer
        scope='owned'
        ownedRow={row}
        grant={grant}
        open
        onOpenChange={onOpenChange}
      />
    </QueryClientProvider>
  )
  return onOpenChange
}

beforeEach(() => {
  useAuthStore.setState({
    auth: {
      ...auth,
      user: { id: 10, username: 'supplier', role: ROLE.CHANNEL_ADMIN },
    },
  })
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/42/keys') {
      return {
        data: {
          success: true,
          data: {
            keys: [{ id: 'key-1', hint: '••••ABCD', status: 1 }],
            multi_key: false,
            strategy: 'random',
          },
        },
      }
    }
    if (url === '/api/owned-channel/default_base_urls') {
      return { data: { success: true, data: { 1: 'https://api.openai.com' } } }
    }
    throw new Error(`Unexpected request: ${url}`)
  })
})

afterEach(() => {
  vi.restoreAllMocks()
  useAuthStore.setState({ auth })
})

test('the standard channel drawer discovers, selects and creates supplier draft models using scoped APIs', async () => {
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/owned-channel/fetch_models') {
      return { data: { success: true, data: ['discovered-model'] } }
    }
    return { data: { success: true, data: { id: 50 } } }
  })
  const user = userEvent.setup()
  const close = renderDrawer()

  expect(screen.getByRole('tablist', { name: 'Provider source' })).toBeVisible()
  expect(
    screen
      .getAllByRole('option')
      .slice(0, 10)
      .map((option) => Number(option.textContent?.match(/#(\d+)/)?.[1]))
      .sort((a, b) => a - b)
  ).toEqual([1, 3, 14, 24, 33, 41, 43, 58, 59, 60])
  expect(
    screen.getByRole('option', { name: 'Azure Built-in #3' })
  ).not.toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.getByRole('option', { name: /AWS Built-in #33/ })
  ).not.toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.getByRole('option', { name: /Vertex.*Built-in #41/ })
  ).not.toHaveAttribute('aria-disabled', 'true')
  expect(
    screen.getByRole('option', { name: 'Ollama Built-in #4' })
  ).toHaveAttribute('aria-disabled', 'true')
  await user.click(screen.getByRole('option', { name: 'OpenAI Built-in #1' }))
  expect(
    screen.getByRole('tab', { name: /Connection & Models/ })
  ).toHaveAttribute('aria-selected', 'true')
  expect(
    screen.getByRole('combobox', {
      name: 'Please Select user groups that can access this channel.',
    })
  ).toBeDisabled()
  expect(screen.getByRole('switch', { name: 'Enabled' })).toHaveAttribute(
    'aria-disabled',
    'true'
  )
  await user.click(screen.getByRole('tab', { name: /Routing & Mapping/ }))
  expect(screen.getByRole('spinbutton', { name: 'Priority' })).toBeDisabled()
  expect(screen.getByRole('spinbutton', { name: 'Weight' })).toBeDisabled()
  await user.click(screen.getByRole('tab', { name: /Connection & Models/ }))
  fireEvent.change(screen.getByRole('textbox', { name: /^Name/ }), {
    target: { value: 'Supplier channel' },
  })
  fireEvent.change(screen.getByRole('textbox', { name: /^Base URL/ }), {
    target: { value: 'https://models.example' },
  })
  fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
    target: { value: 'draft-key' },
  })
  await user.click(screen.getByRole('button', { name: 'Fetch from Upstream' }))
  await user.click(
    await screen.findByRole('checkbox', { name: 'discovered-model' })
  )
  expect(post).toHaveBeenCalledWith(
    '/api/owned-channel/fetch_models',
    {
      type: 1,
      base_url: 'https://models.example',
      key: 'draft-key',
      channel_id: undefined,
    },
    expect.anything()
  )

  await user.click(screen.getByRole('button', { name: 'Create Channel' }))
  await waitFor(() => expect(close).toHaveBeenCalledWith(false))
  expect(post).toHaveBeenCalledWith('/api/owned-channel/', {
    type: 1,
    base_url: 'https://models.example',
    keys: 'draft-key',
    models: 'discovered-model',
    name: 'Supplier channel',
    remark: '',
    mode: 'single',
    status: 2,
    weight: 0,
    priority: 1,
  })
  expect(api.get).toHaveBeenCalledTimes(1)
})

test('an owned draft may discover models with its stored connection and save a same-origin path change without credentials', async () => {
  const user = userEvent.setup()
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: ['discovered-model'] },
  })
  renderDrawer(draft)
  await screen.findByDisplayValue(draft.base_url)
  const key = screen.getByRole('textbox', { name: 'API Key' })
  await waitFor(() => expect(key).toBeEnabled())
  expect(key).toHaveValue('')
  expect(await screen.findByText('••••ABCD')).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Fetch from Upstream' }))
  await screen.findByRole('checkbox', { name: 'discovered-model' })
  expect(post).toHaveBeenCalledWith(
    '/api/owned-channel/fetch_models',
    {
      channel_id: draft.id,
      type: draft.type,
      base_url: draft.base_url,
      key: undefined,
    },
    expect.anything()
  )

  fireEvent.change(screen.getByDisplayValue(draft.base_url), {
    target: { value: 'https://saved.example:443/new-path' },
  })
  await user.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith('/api/owned-channel/42', {
      name: draft.name,
      type: draft.type,
      base_url: 'https://saved.example:443/new-path',
      models: draft.models,
      remark: draft.remark,
      keys: undefined,
    })
  )
  expect(vi.mocked(api.get).mock.calls.map(([url]) => url)).toEqual(
    expect.arrayContaining([
      '/api/owned-channel/42/keys',
      '/api/owned-channel/default_base_urls',
    ])
  )
  expect(
    vi
      .mocked(api.get)
      .mock.calls.every(([url]) =>
        String(url).startsWith('/api/owned-channel/')
      )
  ).toBe(true)
})

test.each([
  { type: 1, url: 'https://other.example' },
  { type: 1, url: 'https://saved.example:8443' },
  { type: 14, url: 'https://saved.example' },
])(
  'a change to $type / $url without a matching reuse grant requires explicit credentials',
  async ({ type, url }) => {
    const user = userEvent.setup()
    const patch = vi
      .spyOn(api, 'patch')
      .mockResolvedValue({ data: { success: true } })
    renderDrawer({ ...draft, can_reuse_key: type === 14 })
    await screen.findByDisplayValue(draft.base_url)
    await waitFor(() =>
      expect(screen.getByRole('textbox', { name: 'API Key' })).toBeEnabled()
    )
    if (type === 14) {
      await user.click(screen.getByRole('button', { name: 'Change provider' }))
      await user.click(
        screen.getByRole('option', { name: 'Anthropic Built-in #14' })
      )
    }
    fireEvent.change(screen.getByDisplayValue(draft.base_url), {
      target: { value: url },
    })
    await user.click(screen.getByRole('button', { name: 'Update Channel' }))
    expect(
      await screen.findAllByText(
        'Re-enter the existing key or provide a new one for this upstream.'
      )
    ).toHaveLength(1)
    expect(patch).not.toHaveBeenCalled()
    fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
      target: { value: 'new-destination-key' },
    })
    await user.click(screen.getByRole('button', { name: 'Update Channel' }))
    await waitFor(() =>
      expect(patch).toHaveBeenCalledWith('/api/owned-channel/42', {
        name: draft.name,
        type,
        base_url: url,
        models: draft.models,
        remark: draft.remark,
        keys: 'new-destination-key',
        key_mode: 'replace',
        expected_base_url: draft.base_url,
        expected_type: draft.type,
      })
    )
  }
)

test('a reusable same-provider key stays private during a host change and discovery waits for save', async () => {
  const user = userEvent.setup()
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  const post = vi.spyOn(api, 'post')
  renderDrawer({ ...draft, can_reuse_key: true })
  await screen.findByText('••••ABCD')
  fireEvent.change(screen.getByDisplayValue(draft.base_url), {
    target: { value: 'https://new.example/v1' },
  })
  expect(screen.getByRole('textbox', { name: /^API Key/ })).toHaveValue('')
  expect(screen.getByText(/Save the new address first/)).toBeVisible()
  await user.click(screen.getByRole('button', { name: 'Fetch from Upstream' }))
  expect(post).not.toHaveBeenCalled()
  await user.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({
        expected_base_url: draft.base_url,
        expected_type: draft.type,
        base_url: 'https://new.example/v1',
      })
    )
  )
  expect(patch.mock.calls[0][1]).not.toHaveProperty('keys', expect.anything())
})

test('saving an unrelated edit keeps existing write-only overrides and preserves the auto-ban flag', async () => {
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({
    ...draft,
    has_header_override: true,
    has_param_override: true,
    auto_ban: 0,
  })
  await screen.findByText('••••ABCD')
  await userEvent.click(screen.getByRole('tab', { name: /Request & Response/ }))
  expect(screen.getByLabelText('Request Header Override')).toBeEnabled()
  expect(screen.getByLabelText('Request Header Override')).toHaveValue('')
  expect(screen.getByLabelText('Parameter Override')).toHaveValue('')
  expect(
    screen.getAllByText('Saved override hidden. Leave blank to keep it.')
  ).toHaveLength(2)
  expect(
    screen.queryByRole('button', { name: 'Passthrough Template' })
  ).not.toBeInTheDocument()
  await userEvent.click(screen.getByRole('tab', { name: /Routing & Mapping/ }))
  expect(screen.getByRole('switch', { name: 'Auto Ban' })).not.toBeChecked()
  await userEvent.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() => expect(patch).toHaveBeenCalled())
  for (const key of ['header_override', 'param_override', 'auto_ban']) {
    expect(patch.mock.calls[0][1]).not.toHaveProperty(key)
  }
})

test('a saved supplier proxy is write-only and omitted when blank', async () => {
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({ ...draft, has_proxy: true })
  await screen.findByText('••••ABCD')
  await userEvent.click(screen.getByRole('tab', { name: /Other Settings/ }))
  const proxy = screen.getByLabelText('Proxy Address')
  expect(proxy).toHaveValue('')
  expect(proxy).toBeEnabled()
  expect(
    screen.getByText('Saved proxy hidden. Leave blank to keep it.')
  ).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() => expect(patch).toHaveBeenCalled())
  expect(patch.mock.calls[0][1]).not.toHaveProperty('proxy')
})

test('removing a saved proxy submits an explicit empty value', async () => {
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({ ...draft, has_proxy: true })
  await screen.findByText('••••ABCD')
  await userEvent.click(screen.getByRole('tab', { name: /Other Settings/ }))
  await userEvent.click(
    screen.getByRole('switch', { name: 'Remove saved proxy' })
  )
  expect(screen.getByLabelText('Proxy Address')).toBeDisabled()
  await userEvent.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({ proxy: '' })
    )
  )
})

test.each([
  'https://proxy.example',
  'http://proxy.example:80',
  'socks5://proxy.example:1080',
])('supplier proxies require public addresses and accept %s', async (next) => {
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer(draft)
  await screen.findByText('••••ABCD')
  await userEvent.click(screen.getByRole('tab', { name: /Other Settings/ }))
  const proxy = screen.getByLabelText('Proxy Address')
  for (const value of [
    'http://10.1.2.3:8000',
    'socks5h://proxy.example:1080',
    'socks5://127.0.0.1:1080',
  ]) {
    fireEvent.change(proxy, { target: { value } })
    await userEvent.click(
      screen.getByRole('button', { name: 'Update Channel' })
    )
    expect(patch).not.toHaveBeenCalled()
    expect(proxy).toHaveAttribute('aria-invalid', 'true')
  }
  fireEvent.change(proxy, { target: { value: next } })
  await userEvent.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({ proxy: next })
    )
  )
})

test('an owner can update the organization, code mapping, auto-ban and both override fields', async () => {
  const user = userEvent.setup()
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({
    ...draft,
    auto_ban: 1,
    openai_organization: 'org-before',
    status_code_mapping: '{"502":"504"}',
  })
  await screen.findByText('••••ABCD')
  const org = screen.getByRole('textbox', { name: 'OpenAI Organization' })
  expect(org).toHaveValue('org-before')
  expect(org).toBeEnabled()
  fireEvent.change(org, { target: { value: 'org-after' } })
  await user.click(screen.getByRole('tab', { name: /Routing & Mapping/ }))
  await user.click(screen.getByRole('switch', { name: 'Auto Ban' }))
  await user.click(screen.getByRole('tab', { name: /Request & Response/ }))
  const status = screen.getByDisplayValue('504')
  expect(status).toBeEnabled()
  fireEvent.change(status, { target: { value: '503' } })
  fireEvent.input(screen.getByLabelText('Request Header Override'), {
    target: { value: '{"X-Environment":"staging"}' },
  })
  fireEvent.input(screen.getByLabelText('Parameter Override'), {
    target: { value: '{"temperature":0.4}' },
  })
  await user.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({
        auto_ban: 0,
        openai_organization: 'org-after',
        header_override: '{"X-Environment":"staging"}',
        param_override: '{"temperature":0.4}',
        status_code_mapping: expect.stringContaining('503'),
      })
    )
  )
})

test('only an explicit removal clears a saved override', async () => {
  const user = userEvent.setup()
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({ ...draft, has_header_override: true })
  await screen.findByText('••••ABCD')
  await user.click(screen.getByRole('tab', { name: /Request & Response/ }))
  await user.click(
    screen.getByRole('button', { name: 'Remove saved override' })
  )
  expect(screen.getByLabelText('Request Header Override')).toHaveValue('{}')
  await user.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({ header_override: '' })
    )
  )
  expect(patch.mock.calls[0][1]).not.toHaveProperty('param_override')
})

test('a new Azure multi-key channel supports more than sixteen credentials', async () => {
  const user = userEvent.setup()
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: { id: 50 } } })
  renderDrawer()
  await user.click(screen.getByRole('option', { name: 'Azure Built-in #3' }))
  await user.click(screen.getByRole('combobox', { name: 'Add Mode' }))
  await user.click(await screen.findByRole('option', { name: /Multi.*Key/i }))
  fireEvent.change(
    screen.getByRole('textbox', { name: /^AZURE_OPENAI_ENDPOINT/ }),
    {
      target: { value: 'https://models.example' },
    }
  )
  const keys = Array.from({ length: 17 }, (_, i) => `demo-key-${i}`).join('\n')
  fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
    target: { value: keys },
  })
  await user.click(screen.getByRole('button', { name: 'Create Channel' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/owned-channel/',
      expect.objectContaining({ type: 3, mode: 'multi_to_single', keys })
    )
  )
})

test('an existing Azure channel accepts a full 256-key replacement', async () => {
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({
    ...draft,
    type: 3,
    cloud: { azure_version: '2025-04-01-preview' },
  })
  await screen.findByText('••••ABCD')
  const keys = Array.from({ length: 256 }, (_, i) => `demo-key-${i}`).join('\n')
  fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
    target: { value: keys },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({ keys, key_mode: 'replace' })
    )
  )
})

test('a production channel owner can change target settings, tag, priority and deployment mapping', async () => {
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  const user = userEvent.setup()
  renderDrawer(
    {
      ...draft,
      platform_blocked: true,
      owned_approved_at: 123,
      group: 'sku',
      weight: 55,
      priority: 1,
      tag: 'prod',
      model_mapping: { 'custom-model': 'demo-alias' },
    },
    {
      owner_user_id: 10,
      enabled: true,
      max_weight: 100,
      groups: ['sku'],
      hosts: [],
      revision: 1,
    }
  )
  const url = await screen.findByDisplayValue(draft.base_url)
  expect(url).toBeEnabled()
  const enable = screen.getByRole('switch', { name: 'Enabled' })
  expect(enable).toHaveAttribute('aria-disabled', 'true')
  expect(enable).not.toBeChecked()
  expect(screen.getByText(/Contact an administrator/)).toBeVisible()
  expect(screen.getByRole('button', { name: 'Change provider' })).toBeEnabled()
  expect(
    screen.getByRole('button', { name: 'Fetch from Upstream' })
  ).toBeEnabled()
  await screen.findByText('••••ABCD')
  fireEvent.change(screen.getByRole('textbox', { name: 'API Key' }), {
    target: { value: 'new-test-key' },
  })
  fireEvent.change(url, { target: { value: 'https://saved.example/v2' } })
  const priority = screen.getByRole('spinbutton', { name: 'Priority' })
  fireEvent.change(priority, { target: { value: '0' } })
  await user.click(screen.getByRole('tab', { name: /Routing & Mapping/ }))
  expect(screen.getByRole('textbox', { name: 'Test Model' })).toBeEnabled()
  fireEvent.change(screen.getByRole('textbox', { name: 'Test Model' }), {
    target: { value: 'custom-model' },
  })
  const mapping = screen.getByDisplayValue('demo-alias')
  fireEvent.change(mapping, { target: { value: 'updated-deployment' } })
  await user.click(screen.getByRole('tab', { name: /Other Settings/ }))
  const tag = screen.getByRole('textbox', { name: 'Tag' })
  expect(tag).toHaveValue('prod')
  fireEvent.change(tag, { target: { value: 'staging' } })
  await user.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({
        base_url: 'https://saved.example/v2',
        keys: 'new-test-key',
        priority: 0,
        tag: 'staging',
        model_mapping: expect.stringContaining('updated-deployment'),
        test_model: 'custom-model',
      })
    )
  )
  expect(patch.mock.calls[0][1]).not.toHaveProperty('status')
})

test('adding a weight to a disabled draft explicitly keeps it paused', async () => {
  const patch = vi.spyOn(api, 'patch').mockResolvedValue({
    data: {
      success: true,
      data: { launches: [{ id: draft.id, state: 'paused' }] },
    },
  })
  renderDrawer(
    { ...draft, group: 'sku', weight: 0 },
    {
      owner_user_id: 10,
      enabled: true,
      max_weight: 100,
      groups: ['sku'],
      hosts: [],
      revision: 1,
    }
  )
  await screen.findByDisplayValue(draft.base_url)
  await screen.findByText('••••ABCD')
  expect(screen.getByRole('switch', { name: 'Enabled' })).not.toBeChecked()
  fireEvent.change(screen.getByRole('spinbutton', { name: 'Target weight' }), {
    target: { value: '15' },
  })
  await userEvent.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith(
      '/api/owned-channel/42',
      expect.objectContaining({ weight: 15, status: 2 })
    )
  )
})

test('the standard add-mode control creates one supplier draft per key', async () => {
  const user = userEvent.setup()
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer()
  await user.click(screen.getByRole('option', { name: 'OpenAI Built-in #1' }))
  await user.click(screen.getByRole('combobox', { name: 'Add Mode' }))
  await user.click(await screen.findByRole('option', { name: /Batch Add/i }))
  fireEvent.change(screen.getByRole('textbox', { name: /^Name/ }), {
    target: { value: 'Batch channels' },
  })
  fireEvent.change(screen.getByRole('textbox', { name: /^Base URL/ }), {
    target: { value: 'https://models.example' },
  })
  fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
    target: { value: 'demo-key-1\ndemo-key-2' },
  })
  await user.click(screen.getByRole('button', { name: 'Create Channel' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/owned-channel/',
      expect.objectContaining({ mode: 'batch', keys: 'demo-key-1\ndemo-key-2' })
    )
  )
})

test.each(['single', 'batch', 'multi_to_single'])(
  'explicit %s launch sends status and priority after checking the configured cap',
  async (mode) => {
    const user = userEvent.setup()
    const post = vi.spyOn(api, 'post').mockImplementation(async (path) => {
      if (path === '/api/owned-channel/fetch_models') {
        return { data: { success: true, data: ['new-model'] } }
      }
      return {
        data: {
          success: true,
          data: { id: 52, launches: [{ state: 'active', id: 52 }] },
        },
      }
    })
    const close = renderDrawer(undefined, {
      owner_user_id: 10,
      enabled: true,
      max_weight: 300,
      groups: ['sku'],
      hosts: ['models.example'],
      revision: 1,
    })
    await user.click(screen.getByRole('option', { name: 'OpenAI Built-in #1' }))
    fireEvent.change(screen.getByRole('textbox', { name: /^Name/ }), {
      target: { value: 'New channel' },
    })
    if (mode !== 'single') {
      await user.click(screen.getByRole('combobox', { name: 'Add Mode' }))
      await user.click(
        await screen.findByRole('option', {
          name: mode === 'batch' ? /Batch Add/i : /Multi.*Key/i,
        })
      )
    }
    fireEvent.change(screen.getByRole('textbox', { name: /^Base URL/ }), {
      target: { value: 'https://models.example' },
    })
    fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
      target: { value: 'dummy-credential' },
    })
    await user.click(
      screen.getByRole('button', { name: 'Fetch from Upstream' })
    )
    await user.click(await screen.findByRole('checkbox', { name: 'new-model' }))
    const toggle = screen.getByRole('switch', {
      name: 'Enabled',
    })
    expect(toggle).not.toBeChecked()
    await user.click(toggle)
    await user.click(screen.getByRole('button', { name: 'Launch channel' }))
    expect(post).toHaveBeenCalledTimes(1)
    await user.type(
      screen.getByRole('spinbutton', { name: 'Target weight' }),
      '300'
    )
    await user.click(screen.getByRole('button', { name: 'Launch channel' }))
    await waitFor(() => expect(close).toHaveBeenCalledWith(false))
    expect(post).toHaveBeenCalledWith('/api/owned-channel/', {
      name: 'New channel',
      status: 1,
      priority: 1,
      ...(mode === 'multi_to_single' ? { key_strategy: 'random' } : {}),
      keys: 'dummy-credential',
      mode,
      base_url: 'https://models.example',
      type: 1,
      models: 'new-model',
      remark: '',
      weight: 300,
      group: 'sku',
    })
  }
)

test.each(['new', 'existing'])(
  'discovery uses the edited proxy and headers before saving a %s channel',
  async (mode) => {
    const user = userEvent.setup()
    const post = vi
      .spyOn(api, 'post')
      .mockResolvedValue({ data: { success: true, data: ['fresh-model'] } })
    if (mode === 'new') {
      renderDrawer()
      await user.click(
        screen.getByRole('option', { name: 'OpenAI Built-in #1' })
      )
      fireEvent.change(screen.getByRole('textbox', { name: /^Base URL/ }), {
        target: { value: 'https://models.example' },
      })
      fireEvent.change(screen.getByRole('textbox', { name: /^API Key/ }), {
        target: { value: 'draft-key' },
      })
    } else {
      renderDrawer({ ...draft, has_proxy: true, has_header_override: true })
      await screen.findByText('••••ABCD')
    }
    await user.click(screen.getByRole('tab', { name: /Other Settings/ }))
    fireEvent.change(screen.getByLabelText('Proxy Address'), {
      target: { value: 'https://public.example:8888' },
    })
    await user.click(screen.getByRole('tab', { name: /Request & Response/ }))
    fireEvent.input(screen.getByLabelText('Request Header Override'), {
      target: { value: '{"X-Env":"staging"}' },
    })
    await user.click(screen.getAllByRole('tab')[0])
    await user.click(
      screen.getByRole('button', { name: 'Fetch from Upstream' })
    )
    await waitFor(() =>
      expect(post).toHaveBeenCalledWith(
        '/api/owned-channel/fetch_models',
        expect.objectContaining({
          proxy: 'https://public.example:8888',
          header_override: '{"X-Env":"staging"}',
        }),
        expect.anything()
      )
    )
  }
)

test('masked previews remain read-only and unchanged parameters are omitted from unrelated edits', async () => {
  const user = userEvent.setup()
  const patch = vi
    .spyOn(api, 'patch')
    .mockResolvedValue({ data: { success: true } })
  renderDrawer({
    ...draft,
    has_proxy: true,
    proxy_display: 'https://masked.example:9999',
    has_header_override: true,
    header_override_names: ['X-Tenant'],
    has_param_override: true,
    param_override: '{"temperature":0.3}',
  })
  await screen.findByText('••••ABCD')
  await user.click(screen.getByRole('tab', { name: /Other Settings/ }))
  expect(screen.getByText(/masked\.example/)).toBeVisible()
  expect(screen.getByLabelText('Proxy Address')).toHaveValue('')
  await user.click(screen.getByRole('tab', { name: /Request & Response/ }))
  expect(screen.getByText(/X-Tenant/)).toBeVisible()
  expect(screen.getByLabelText('Parameter Override')).toHaveValue(
    '{"temperature":0.3}'
  )
  await user.click(screen.getByRole('button', { name: 'Update Channel' }))
  await waitFor(() => expect(patch).toHaveBeenCalled())
  for (const field of ['proxy', 'header_override', 'param_override']) {
    expect(patch.mock.calls[0][1]).not.toHaveProperty(field)
  }
})
