//! deck-os UI, independent of the hardware: the firmware and the simulator are thin shells
//! around [`os::Os`].

pub mod gfx;
pub mod grid;
pub mod os;
pub mod scene;
pub mod splash;
pub mod text;
pub mod theme;
pub mod widgets;
pub mod wire;
