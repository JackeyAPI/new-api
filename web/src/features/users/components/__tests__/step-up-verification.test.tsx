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
import type { Row } from '@tanstack/react-table'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useEffect } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { readSupplierGrant } from '../../api'
import type { User } from '../../types'
import { DataTableRowActions } from '../data-table-row-actions'
import { SupplierGrantDialog } from '../dialogs/supplier-grant-dialog'
import { UsersDeleteDialog } from '../users-delete-dialog'
import { UsersMutateDrawer } from '../users-mutate-drawer'
import { UsersProvider, useUsers } from '../users-provider'

const target: User = {
  id: 2,
  username: 'managed-user',
  display_name: 'Managed user',
  role: 1,
  status: 1,
  quota: 0,
  used_quota: 0,
  request_count: 0,
  group: 'default',
}

function mockVerification(scope: string, proofToken: string) {
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/verify/methods') {
      return {
        data: {
          success: true,
          data: {
            scope,
            methods: [{ method: '2fa', available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }
    }
    return { data: { success: true, data: [] } }
  })
  return {
    data: {
      success: true,
      data: {
        proof_token: proofToken,
        method: '2fa',
        scope,
        expires_at: Math.floor(Date.now() / 1000) + 60,
      },
    },
  }
}

function OpenDeleteDialog() {
  const users = useUsers()
  useEffect(() => {
    users.setCurrentRow(target)
    users.setOpen('delete')
    // The harness only seeds provider state once on mount.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
  return null
}

function renderInProvider(children: React.ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <UsersProvider>{children}</UsersProvider>
    </QueryClientProvider>
  )
}

async function completeTwoFactorVerification() {
  await userEvent.type(
    await screen.findByLabelText('Authenticator code or backup code'),
    '123456'
  )
  await userEvent.click(screen.getByRole('button', { name: 'Verify' }))
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})

it('creating a channel administrator requires proof bound to the channel administrator role', async () => {
  const user = userEvent.setup()
  const proof = mockVerification('admin.user.create', 'channel-admin-proof')
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/verify') return proof
    if (url === '/api/user/') return { data: { success: true } }
    throw new Error(`Unexpected POST ${url}`)
  })
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'root',
    role: ROLE.SUPER_ADMIN,
  })
  renderInProvider(<UsersMutateDrawer open onOpenChange={() => undefined} />)

  await user.type(screen.getByLabelText('Username'), 'channel-operator')
  await user.type(screen.getByLabelText('Password'), 'temporary password')
  await user.click(screen.getByRole('combobox', { name: 'Role' }))
  await user.click(await screen.findByRole('option', { name: 'Channel Admin' }))
  await user.click(screen.getByRole('button', { name: 'Save changes' }))

  await screen.findByLabelText('Authenticator code or backup code')
  expect(post).not.toHaveBeenCalledWith(
    '/api/user/',
    expect.anything(),
    expect.anything()
  )
  await completeTwoFactorVerification()
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/user/',
      expect.objectContaining({ role: ROLE.CHANNEL_ADMIN }),
      expect.objectContaining({
        headers: { 'X-Security-Proof': 'channel-admin-proof' },
        singleUseAuthorization: true,
      })
    )
  )
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      scope: 'admin.user.create',
      context: { role: ROLE.CHANNEL_ADMIN },
    }),
    expect.anything()
  )
})

it('a site administrator cannot select the channel administrator role', async () => {
  const user = userEvent.setup()
  mockVerification('admin.user.create', 'unused-proof')
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'admin',
    role: ROLE.ADMIN,
  })
  renderInProvider(<UsersMutateDrawer open onOpenChange={() => undefined} />)

  await user.click(screen.getByRole('combobox', { name: 'Role' }))
  await screen.findByRole('option', { name: 'Common User' })
  expect(
    screen.queryByRole('option', { name: 'Channel Admin' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('option', { name: 'Admin' })
  ).not.toBeInTheDocument()
})

it.each([
  [ROLE.ADMIN, false],
  [ROLE.SUPER_ADMIN, true],
] as const)(
  'shows channel administrator row actions for role %i only when allowed',
  (role, allowed) => {
    useAuthStore.getState().auth.setUser({ id: 1, username: 'operator', role })
    renderInProvider(
      <DataTableRowActions
        row={{ original: { ...target, role: ROLE.CHANNEL_ADMIN } } as Row<User>}
      />
    )

    if (allowed) {
      expect(screen.getByRole('button', { name: 'Edit' })).toBeVisible()
      expect(screen.getByRole('button', { name: 'Open menu' })).toBeVisible()
    } else {
      expect(
        screen.queryByRole('button', { name: 'Edit' })
      ).not.toBeInTheDocument()
      expect(
        screen.queryByRole('button', { name: 'Open menu' })
      ).not.toBeInTheDocument()
    }
  }
)

it('deleting a user sends the request only with a single-use proof for that user', async () => {
  const proof = mockVerification('admin.user.delete', 'delete-proof')
  const post = vi.spyOn(api, 'post').mockResolvedValue(proof)
  const del = vi
    .spyOn(api, 'delete')
    .mockResolvedValue({ data: { success: true } })
  renderInProvider(
    <>
      <OpenDeleteDialog />
      <UsersDeleteDialog />
    </>
  )
  await userEvent.click(await screen.findByRole('button', { name: 'Delete' }))
  await screen.findByLabelText('Authenticator code or backup code')
  expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
  expect(del).not.toHaveBeenCalled()
  await completeTwoFactorVerification()
  await waitFor(() =>
    expect(del).toHaveBeenCalledWith(
      '/api/user/2/',
      expect.objectContaining({
        headers: { 'X-Security-Proof': 'delete-proof' },
        singleUseAuthorization: true,
      })
    )
  )
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      scope: 'admin.user.delete',
      context: { user_id: 2 },
    }),
    expect.anything()
  )
})

it('cancelling verification leaves the user untouched and returns to the confirmation', async () => {
  mockVerification('admin.user.delete', 'delete-proof')
  const del = vi.spyOn(api, 'delete')
  renderInProvider(
    <>
      <OpenDeleteDialog />
      <UsersDeleteDialog />
    </>
  )
  await userEvent.click(await screen.findByRole('button', { name: 'Delete' }))
  await screen.findByLabelText('Authenticator code or backup code')
  await userEvent.keyboard('{Escape}')
  await screen.findByRole('alertdialog')
  expect(del).not.toHaveBeenCalled()
})

it('disabling a user from the row menu binds the proof to the user and action', async () => {
  const proof = mockVerification('admin.user.manage', 'manage-proof')
  const post = vi.spyOn(api, 'post').mockImplementation(async (url) => {
    if (url === '/api/verify') return proof
    if (url === '/api/user/manage') return { data: { success: true } }
    throw new Error(`Unexpected POST ${url}`)
  })
  renderInProvider(
    <DataTableRowActions row={{ original: target } as Row<User>} />
  )
  await userEvent.click(screen.getByRole('button', { name: 'Open menu' }))
  await userEvent.click(
    await screen.findByRole('menuitem', { name: 'Disable' })
  )
  expect(post).not.toHaveBeenCalledWith(
    '/api/user/manage',
    expect.anything(),
    expect.anything()
  )
  await completeTwoFactorVerification()
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/user/manage',
      { id: 2, action: 'disable' },
      expect.objectContaining({
        headers: { 'X-Security-Proof': 'manage-proof' },
        singleUseAuthorization: true,
      })
    )
  )
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      scope: 'admin.user.manage',
      context: { user_id: 2, action: 'disable' },
    }),
    expect.anything()
  )
})

it.each([
  { hosts: null },
  { hosts: undefined },
  { hosts: [' '] },
  { hosts: [null] },
])(
  'rejects a malformed supplier host list $hosts instead of treating it as unrestricted',
  async ({ hosts }) => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: { owner_user_id: 2, enabled: true, hosts } },
    })
    await expect(
      readSupplierGrant(2, new AbortController().signal)
    ).rejects.toThrow('Invalid parameters')
  }
)

it('shows a grant load error without a simultaneous loading state for groups', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (path) => {
    if (path === '/api/group/') return new Promise<never>(() => {})
    throw new Error('unavailable')
  })
  renderInProvider(<SupplierGrantDialog owner={target} close={vi.fn()} />)
  expect(await screen.findByRole('button', { name: 'Retry' })).toBeVisible()
  expect(screen.queryByText('Loading...')).toBeNull()
})

it.each([
  'keep hosts',
  'clear hosts',
  'keep empty list',
  'revoke',
  'revision conflict',
])(
  'binds supplier permissions to the exact owner, hosts, cap and revision on %s',
  async (action) => {
    const user = userEvent.setup()
    const scope = 'admin.supplier_grant.update'
    const grant = {
      owner_user_id: 2,
      groups: ['sku'],
      hosts: action === 'keep empty list' ? [] : ['vendor.example'],
      revision: 7,
      enabled: true,
      max_weight: 100,
    }
    useAuthStore
      .getState()
      .auth.setUser({ id: 1, username: 'root', role: ROLE.SUPER_ADMIN })
    vi.spyOn(api, 'get').mockImplementation(async (path) => {
      if (path === '/api/verify/methods') {
        return {
          data: {
            success: true,
            data: {
              scope,
              methods: [{ method: '2fa', available: true }],
              oauth_providers: [],
              password_encryption_enabled: false,
            },
          },
        }
      }
      if (path === '/api/channel/supplier-grants/2') {
        return { data: { success: true, data: grant } }
      }
      return { data: { success: true, data: ['sku'] } }
    })
    const verify = vi.spyOn(api, 'post').mockResolvedValue({
      data: {
        success: true,
        data: {
          method: '2fa',
          scope,
          proof_token: 'permission-proof',
          expires_at: Math.floor(Date.now() / 1000) + 60,
        },
      },
    })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    if (action === 'revision conflict') {
      put.mockRejectedValueOnce({ response: { status: 409 } })
    }
    renderInProvider(
      <DataTableRowActions
        row={{ original: { ...target, role: ROLE.CHANNEL_ADMIN } } as Row<User>}
      />
    )
    await user.click(screen.getByRole('button', { name: 'Open menu' }))
    await user.click(
      await screen.findByRole('menuitem', { name: 'Supplier permissions' })
    )
    const max = await screen.findByRole('spinbutton', {
      name: 'Maximum channel weight',
    })
    await user.clear(max)
    await user.type(max, '1001')
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    expect(await screen.findByRole('alert')).toBeVisible()
    expect(verify).not.toHaveBeenCalled()
    await user.clear(max)
    await user.type(max, '500')
    const hosts = screen.getByRole('textbox', {
      name: 'Allowed upstream hosts',
    })
    expect(hosts).toHaveValue(grant.hosts.join('\n'))
    expect(hosts).toHaveAccessibleDescription(
      /Leave blank to allow all public hosts that pass security checks/
    )
    if (action === 'clear hosts') await user.clear(hosts)
    if (action === 'revoke') {
      await user.click(
        screen.getByRole('switch', {
          name: 'Allow self-service launch and weight changes',
        })
      )
    }
    await user.click(screen.getByRole('button', { name: 'Save permissions' }))
    await screen.findByLabelText('Authenticator code or backup code')
    expect(put).not.toHaveBeenCalled()
    await completeTwoFactorVerification()
    const value =
      action === 'revoke'
        ? { ...grant, enabled: false, max_weight: 0, groups: [], hosts: [] }
        : {
            ...grant,
            max_weight: 500,
            hosts: action === 'clear hosts' ? [] : grant.hosts,
          }
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith(
        '/api/channel/supplier-grants/2',
        value,
        expect.objectContaining({
          singleUseAuthorization: true,
          headers: { 'X-Security-Proof': 'permission-proof' },
        })
      )
    )
    expect(verify).toHaveBeenCalledWith(
      '/api/verify',
      expect.objectContaining({ scope, context: value }),
      expect.anything()
    )
    if (action === 'revision conflict') {
      const reload = await screen.findByRole('button', { name: 'Reload' })
      expect(
        screen.getByRole('button', { name: 'Save permissions' })
      ).toBeDisabled()
      vi.mocked(api.get).mockResolvedValueOnce({
        data: {
          success: true,
          data: { ...grant, revision: 8, max_weight: 250 },
        },
      })
      await user.click(reload)
      await waitFor(() =>
        expect(screen.getByRole('spinbutton')).toHaveValue(250)
      )
      expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull()
      expect(put).toHaveBeenCalledTimes(1)
      expect(verify).toHaveBeenCalledTimes(1)
    }
  }
)

it('does not expose supplier grants to a regular administrator', () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  const read = vi.spyOn(api, 'get')
  renderInProvider(
    <DataTableRowActions
      row={{ original: { ...target, role: ROLE.CHANNEL_ADMIN } } as Row<User>}
    />
  )
  expect(
    screen.queryByRole('button', { name: 'Open menu' })
  ).not.toBeInTheDocument()
  expect(read).not.toHaveBeenCalled()
})

it('a regular administrator cannot edit or disable a peer administrator', () => {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, username: 'admin', role: ROLE.ADMIN })
  renderInProvider(
    <DataTableRowActions
      row={{ original: { ...target, role: ROLE.ADMIN } } as Row<User>}
    />
  )
  expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Open menu' })
  ).not.toBeInTheDocument()
})
