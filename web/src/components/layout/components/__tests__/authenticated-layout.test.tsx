import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { statusQueryOptions } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { AuthenticatedLayout } from '../authenticated-layout'
import { Footer } from '../footer'

const saved = useSystemConfigStore.getState().config
afterEach(() => {
  useAuthStore.getState().auth.reset('idle')
  useSystemConfigStore.getState().setConfig(saved)
  vi.restoreAllMocks()
})

async function renderRoute(component: () => React.ReactElement) {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  const root = createRootRoute()
  const page = createRoute({ getParentRoute: () => root, path: '/', component })
  const login = createRoute({
    getParentRoute: () => root,
    path: '/sign-in',
    component: () => <h1>Sign in again</h1>,
  })
  const router = createRouter({
    routeTree: root.addChildren([page, login]),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  const client = new QueryClient()
  client.setQueryData(statusQueryOptions.queryKey, {})
  const view = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  return () => {
    view.unmount()
    client.clear()
  }
}

it('returns an expired protected page to sign-in', async () => {
  useAuthStore.getState().auth.reset('complete')
  const cleanup = await renderRoute(() => (
    <AuthenticatedLayout>
      <main>private</main>
    </AuthenticatedLayout>
  ))
  try {
    expect(
      await screen.findByRole('heading', { name: 'Sign in again' })
    ).toBeVisible()
    expect(screen.queryByText('private')).not.toBeInTheDocument()
  } finally {
    cleanup()
  }
})

it('shows legitimate custom footer formatting without active content', async () => {
  useSystemConfigStore.getState().setConfig({
    footerHtml:
      '<strong>Company</strong><a href="https://example.org">Contact</a><img alt="badge" onerror="void 0"><a href="javascript:void(0)">unsafe</a><script>void 0</script>',
  })
  const cleanup = await renderRoute(() => <Footer />)
  try {
    const footer = await screen.findByRole('contentinfo')
    expect(screen.getByText('Company').tagName).toBe('STRONG')
    expect(screen.getByRole('link', { name: 'Contact' })).toHaveAttribute(
      'href',
      'https://example.org'
    )
    expect(screen.getByRole('img', { name: 'badge' })).not.toHaveAttribute(
      'onerror'
    )
    expect(screen.getByText('unsafe')).not.toHaveAttribute('href')
    expect(footer.querySelector('script')).toBeNull()
  } finally {
    cleanup()
  }
})
