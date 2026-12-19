<template>
  <div class="d-flex align-center">
    <v-text-field v-if="oidc" ref="input" :value="url" @focus="selectAll" @click="selectAll"
      hide-details outlined readonly dense />
    <v-text-field
      v-else
      ref="input"
      :append-icon="showPass ? 'mdi-eye' : 'mdi-eye-off'"
      :value="showPass ? password : '*****'"
      @click:append="togglePass"
      @click="showPass && selectAll()"
      @focus="showPass && selectAll()"
      hide-details
      outlined
      readonly
      dense
    ></v-text-field>

    <v-spacer />

    <v-tooltip bottom v-if="room && !oidc">
      <template v-slot:activator="{ on, attrs }">
        <v-btn v-bind="attrs" v-on="on" :disabled="!room.running" :href="url" target="_blank" small>
          <v-icon small>mdi-open-in-new</v-icon>
        </v-btn>
      </template>
      <span>{{ label }}</span>
    </v-tooltip>

    <v-spacer />

    <v-tooltip bottom v-if="room">
      <template v-slot:activator="{ on, attrs }">
        <v-btn v-bind="attrs" v-on="on" :disabled="!oidc && !room.running" @click="copyToClipboard" aria-label="Copy link" small>
          <v-icon small v-if="copied">mdi-clipboard-check-multiple</v-icon>
          <v-icon small v-else>mdi-clipboard-multiple-outline</v-icon>
        </v-btn>
      </template>
      <span>copy link to clipboard</span>
    </v-tooltip>
  </div>
</template>

<script lang="ts">
import { Vue, Component, Prop } from 'vue-property-decorator'

import {
  RoomEntry,
} from '@/api/index'

@Component
export default class RoomLink extends Vue {
  @Prop(String) readonly roomId!: string
  @Prop(String) readonly password!: string
  @Prop(String) readonly label!: string

  public showPass = false
  public copied = false

  get room(): RoomEntry {
    return this.$store.state.rooms.find(({ id }: RoomEntry) => id == this.roomId)
  }

  get oidc(): boolean {
    return this.$store.state.roomsConfig.oidc_enabled
  }

  get url() {
    if (this.oidc) return this.room.url
    return this.room.url + '?pwd=' + encodeURIComponent(this.password)
  }
  
  togglePass() {
    this.showPass = !this.showPass
    if (this.showPass) {
      window.setTimeout(() => {
        this.selectAll()
      }, 0)
    }
  }

  selectAll() {
    (this.$refs.input as Vue & {
      $el: () => HTMLElement;
    }).$el.querySelector('input')?.select();
  }

  private copiedTimeout = 0

  async copyToClipboard() {
    if (this.copiedTimeout) {
      window.clearInterval(this.copiedTimeout)
    }

    try {
      await navigator.clipboard.writeText(this.url)
      this.copied = true
    } catch {
      this.copied = false
      this.$swal({ title: 'Could not copy link', text: 'Allow clipboard access in your browser and try again.', icon: 'error' })
      return
    }

    this.copiedTimeout = window.setTimeout(() => {
      this.copied = false
      this.copiedTimeout = 0
    }, 3000)
  }
}
</script>
