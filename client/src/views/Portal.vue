<template>
  <v-container style="max-width: 860px">
    <div class="d-flex flex-wrap align-center mb-5">
      <div>
        <h1 class="text-h4">My rooms</h1>
        <div v-if="portal" class="mt-1 text-break">Signed in as <strong>{{ portal.username }}</strong></div>
      </div>
      <v-spacer />
      <v-btn text :loading="loading" :disabled="creating" @click="load">Refresh</v-btn>
      <form action="/auth/logout" method="post">
        <v-btn type="submit" outlined>Sign out</v-btn>
      </form>
    </div>

    <v-alert v-if="error" type="error" class="text-break">
      {{ error }} <v-btn v-if="expired" text href="/user/">Sign in</v-btn>
    </v-alert>

    <template v-if="portal">
      <v-card v-if="portal.allow_create" class="mb-5">
        <v-card-title>Create a room</v-card-title>
        <v-card-text>
          <p>Start with a fresh Chromium profile. Only you and the management administrators can enter until an administrator grants access.</p>
          <v-form v-model="valid" @submit.prevent="create">
            <v-row align="start">
              <v-col cols="12" sm>
                <v-text-field v-model="name" label="Room name" :rules="[nameRule]" maxlength="63" :disabled="creating"
                  autocomplete="off" hide-details="auto" outlined dense />
              </v-col>
              <v-col cols="auto">
                <v-btn type="submit" color="success" :loading="creating" :disabled="loading || !valid || !name">Create and start</v-btn>
              </v-col>
            </v-row>
          </v-form>
        </v-card-text>
      </v-card>

      <v-card>
        <v-list v-if="portal.rooms.length" two-line>
          <v-list-item v-for="room in portal.rooms" :key="room.id">
            <v-list-item-content>
              <v-list-item-title>{{ room.name }}</v-list-item-title>
              <v-list-item-subtitle>{{ room.status }}</v-list-item-subtitle>
            </v-list-item-content>
            <v-list-item-action>
              <v-btn color="primary" :href="room.url" target="_blank" rel="noopener" :disabled="!room.running || room.paused">
                Open room
              </v-btn>
            </v-list-item-action>
          </v-list-item>
        </v-list>
        <v-card-text v-else>No rooms are available to you. Ask an administrator for access.</v-card-text>
      </v-card>
    </template>
  </v-container>
</template>

<script lang="ts">
import { Vue, Component } from 'vue-property-decorator'
import axios from 'axios'
import { Configuration, UserApi, UserPortal } from '@/api/index'
import { apiError } from '@/utils/apiError'
import { roomNameRule } from '@/utils/roomName'

const users = new UserApi(new Configuration({ basePath: location.origin }))

@Component
export default class Portal extends Vue {
  portal: UserPortal | null = null
  loading = false
  creating = false
  expired = false
  error = ''
  name = ''
  valid = true
  nameRule = roomNameRule

  mounted() {
    this.load()
  }

  async load() {
    this.loading = true
    this.error = ''
    try {
      this.portal = (await users.userPortal()).data
    } catch (e) {
      this.portal = null
      this.showError(e)
    } finally {
      this.loading = false
    }
  }

  async create() {
    if (!this.portal?.allow_create || this.loading || this.creating || !this.valid || !this.name) return
    this.creating = true
    this.error = ''
    try {
      const room = await users.userRoomCreate({ name: this.name })
      this.portal.rooms.unshift(room.data)
      this.name = ''
    } catch (e) {
      this.showError(e)
    } finally {
      this.creating = false
    }
  }

  showError(e: unknown) {
    const status = axios.isAxiosError(e) ? e.response?.status : undefined
    if (status === 403 && this.portal) this.portal.allow_create = false
    this.expired = status === 401
    if (this.expired) this.portal = null
    this.error = this.expired ? 'Your session expired.' : apiError(e)
  }
}
</script>
