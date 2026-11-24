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
import { describe, expect, it } from 'vitest'

import { getPublicApiInfo } from '../public-api-address'

const portal = 'https://portal.example.com'
const api = 'https://api.example.com'

describe('public API addresses in client exports', () => {
  it('uses the first usable public gateway and adds protocol paths only once', () => {
    const result = getPublicApiInfo(
      {
        server_address: portal,
        api_info: [
          { url: 'https://user:password@bad.example.com' },
          { url: 'http://insecure.example.com' },
          { url: 'https://bad.example.com?token=not-for-export' },
          { url: 'https://regional.example.com/gateway/v1/chat/completions/' },
          { url: 'https://second.example.com' },
        ],
      },
      api,
      portal
    )
    expect(result.items).toHaveLength(2)
    expect(result.baseUrl).toBe('https://regional.example.com/gateway')
  })

  it('uses the deployment gateway even before status loads or when the list is disabled', () => {
    expect(getPublicApiInfo(null, api, portal).baseUrl).toBe(api)
    expect(
      getPublicApiInfo(
        {
          api_info_enabled: false,
          api_info: [{ url: portal }],
          server_address: portal,
        },
        api,
        portal
      ).baseUrl
    ).toBe(api)
  })

  it('retains the configured site and same-origin fallbacks on other installations', () => {
    expect(
      getPublicApiInfo({ server_address: api }, undefined, portal).baseUrl
    ).toBe(api)
    expect(getPublicApiInfo(null, undefined, portal).baseUrl).toBe(portal)
    expect(
      getPublicApiInfo(null, undefined, 'http://localhost:3000').baseUrl
    ).toBe('http://localhost:3000')
  })
})
