# Arduino firmware variants

The [standard five-slider sketch](./deej-5-sliders-vanilla/deej-5-sliders-vanilla.ino) samples analog inputs A0 through A4. The variants below send the same pipe-separated values from 0 to 1023 over a 9600-baud serial connection.

## Filtered sliders

The [filtered sketch](./deej-filtered-sliders/deej-filtered-sliders.ino) uses the same pins as the standard sketch. It sends a new frame when a reading crosses the noise threshold and resends the current frame twice per second. Adjust `threshold` for your sliders and set `noise_reduction: off` in the desktop config to use only the firmware filter. The filtering idea comes from [3DASSS/deej](https://github.com/3DASSS/deej/blob/8d512b0/arduino/deej-5-sliders-vanilla/deej-noise-reduction.ino).

## RGB volume indicators

The [LED sketch](./deej-sliders-with-leds/deej-sliders-with-leds.ino) uses A0 through A4 for the knobs and one addressable WS2812/NeoPixel RGB LED per knob. Install **Adafruit NeoPixel** in the Arduino Library Manager. Connect D6 through a 330 Ω resistor to the first LED's **DIN**, then connect each LED's **DOUT** to the next LED's **DIN**. Feed the LEDs from a suitable 5 V supply and connect its ground to the Arduino ground. The first LED corresponds to A0. [NeoPixel wiring guide](https://learn.adafruit.com/adafruit-neopixel-uberguide/best-practices)

The LEDs are off at zero and progress from green through yellow to red as the level rises. By default, A0 is the master. Its LED follows its knob directly and sets the upper end of the color range for the other knobs. With the master at 60%, turning a channel all the way up gives it the same color as the master. Turning that channel halfway gives it the color for 30%.

Set `masterIndex` to the zero-based index of your master knob, or to `-1` to give every knob the full color range. Match `invertSliders` to `invert_sliders` in the desktop config. The colors follow the physical knob positions and the master scaling applies to the LEDs.

## Rotary encoder and LCD

The [rotary sketch](./deej-rotary-controller/deej-rotary-controller.ino) uses the `RotaryEncoder` and `LiquidCrystal I2C` Arduino libraries. Connect encoder A, B and the push button to pins 8, 9 and 7 respectively, with the button wired to ground. Connect the 16×2 display to the board's I²C pins. The sketch uses display address `0x27`. [YaMoef controller](https://github.com/YaMoef/deej/blob/6ee9049/Arduino/deej_controller_no_eeprom/deej_controller_no_eeprom.ino)

Turn to select one of seven channels, press to start editing, turn to adjust the volume, and press again to return to channel selection. Each channel starts at the configured `initialVolume` percentage whenever the controller resets, and the desktop client applies that frame on connection. Map channel numbers 0 through 6 in `config.yaml` and use `noise_reduction: off` for one-percent adjustments.
